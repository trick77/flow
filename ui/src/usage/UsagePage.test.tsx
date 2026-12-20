import { fireEvent, render, screen, within } from "@testing-library/react";

import type {
  AgentCatalog,
  TokenUsage,
  UsageLimits,
  UsageReport,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { formatCompact, formatUsd } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { tokenTotal as total } from "../composer/usage";
import { UsagePage } from "./UsagePage";

const en = resources.en.usage;

const STORAGE = "flow:usage-page:v1";

const MIN = 60_000;

const tok = (input = 0, output = 0): TokenUsage => ({
  inputTokens: input,
  outputTokens: output,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
});

const caps = {
  taskStop: false,
  taskStopInTurn: false,
  autoAsks: false,
  planApproval: false,
  steer: false,
};

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: caps,
      models: [
        { id: "claude-fable-5-2", label: "Fable 5.2" },
        { id: "claude-opus-5-5", label: "Opus 5.5" },
      ],
    },
  ],
  modes: [],
};

function base(over: Partial<UsageReport> = {}): UsageReport {
  const fable = {
    provider: "claude",
    model: "claude-fable-5-2",
    turns: 10,
    usage: tok(1000, 2000),
    costUsd: 12.5,
  };
  const opus = {
    provider: "claude",
    model: "claude-opus-5-5",
    turns: 4,
    usage: tok(100, 200),
    costUsd: 5.25,
  };
  return {
    from: "2026-11-10T00:00:00+01:00",
    to: "2026-12-10T00:00:00+01:00",
    days: 30,
    timeZone: "Europe/Zurich",
    totals: { turns: 14, sessions: 1, usage: tok(3300), costUsd: 17.75 },
    models: [fable, opus],
    daily: [{ day: "2026-12-09", models: [fable, opus] }],
    projects: [
      { projectId: "p1", name: "flow", usage: fable.usage, costUsd: 12.5 },
    ],
    roles: [{ role: "standard", usage: fable.usage, costUsd: 12.5 }],
    helpers: { calls: 2, inputTokens: 100, outputTokens: 20, costUsd: 0.5 },
    sessions: [
      {
        sessionId: "s1",
        projectId: "p1",
        provider: "claude",
        title: "Fix the bug",
        projectName: "flow",
        model: "claude-fable-5-2",
        turns: 10,
        usage: fable.usage,
        archived: false,
        deleted: false,
        costUsd: 12.5,
      },
    ],
    time: {
      agentMs: (4 * 60 + 11) * MIN,
      waitingMs: 90 * MIN,
      sessions: 2,
      daily: [
        { day: "2026-12-08", agentMs: 60 * MIN, waitingMs: 30 * MIN },
        {
          day: "2026-12-09",
          agentMs: (3 * 60 + 11) * MIN,
          waitingMs: 60 * MIN,
        },
      ],
      mergedSessions: 1,
      medianSessionAgentMs: 38 * MIN,
      medianSessionMs: 71 * MIN,
      turns: 14,
      medianTurnMs: 160_000,
      medianWaitMs: 6 * MIN,
      longest: [
        {
          sessionId: "s1",
          projectId: "p1",
          title: "Fix the bug",
          projectName: "flow",
          archived: false,
          deleted: false,
          agentMs: 3 * 60 * MIN,
          waitingMs: 45 * MIN,
          turns: 10,
        },
        {
          sessionId: "s2",
          projectId: "p1",
          archived: false,
          deleted: true,
          agentMs: 71 * MIN,
          waitingMs: 45 * MIN,
          turns: 4,
        },
      ],
    },
    ...over,
  };
}

const limits: UsageLimits = {
  limits: [
    {
      provider: "claude",
      limitType: "five_hour",
      status: "allowed",
      changedAt: "2026-12-10T11:00:00Z",
      utilization: 0.34,
    },
  ],
  history: [],
};

function routes(report: UsageReport) {
  return {
    "GET /api/agents": json(200, catalog),
    "GET /api/usage": json(200, report),
    "GET /api/usage/limits": json(200, limits),
  };
}

function showTab(name: string) {
  fireEvent.click(screen.getByRole("tab", { name }));
}

const usageCalls = (calls: { url: string }[]) =>
  calls.filter((c) => c.url.startsWith("/api/usage?")).length;
const limitCalls = (calls: { url: string }[]) =>
  calls.filter((c) => c.url === "/api/usage/limits").length;

afterEach(() => {
  localStorage.removeItem(STORAGE);
  resetCatalog();
});

beforeEach(() => {
  resetCatalog();
});

describe("UsagePage", () => {
  it("asks for thirty days first and loads a new range on click", async () => {
    const seven = base({
      days: 7,
      totals: { turns: 1, sessions: 1, usage: tok(123_456_789) },
    });
    const calls = routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": [json(200, base()), json(200, seven)],
    });
    render(<UsagePage />);
    await screen.findAllByText(formatCompact(total(base().totals.usage)));
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "/api/usage?days=30",
    );
    fireEvent.click(screen.getByRole("radio", { name: "7d" }));
    await screen.findAllByText(formatCompact(123_456_789));
    expect(calls.some((c) => c.url.includes("days=7"))).toBe(true);
  });

  it("switches the hero and the figures to cost", async () => {
    const report = base();
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    fireEvent.click(screen.getByRole("radio", { name: en.measureCost }));
    expect(screen.getByText(en.heroCost)).toBeInTheDocument();
    expect(
      screen.getAllByText(formatUsd(report.totals.costUsd ?? 0)).length,
    ).toBeGreaterThan(0);
  });

  it("opens a model's dialog on Models without a new read, focus back on Escape", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    expect(screen.getByRole("heading", { name: en.breakdown })).toBeTruthy();
    const open = screen.getByRole("button", { name: /Open Opus 5.5/ });
    open.focus();
    fireEvent.click(open);
    const dialog = screen.getByRole("dialog", { name: "Opus 5.5" });
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(open).toHaveFocus();
    expect(usageCalls(calls)).toBe(1);
  });

  it("shows the error text and retries the selected range", async () => {
    routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": [json(500, { code: "internal" }), json(200, base())],
    });
    render(<UsagePage />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(resources.en.errors.internal);
    fireEvent.click(screen.getByRole("radio", { name: "30d" }));
    await screen.findByText(en.heroTokens);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("restores the stored range and measure", async () => {
    localStorage.setItem(STORAGE, JSON.stringify({ days: 7, measure: "cost" }));
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroCost);
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "days=7",
    );
  });

  it("lists the tabs in order and splits projects, roles and sessions", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent)).toEqual([
      en.tabOverview,
      en.tabModels,
      en.tabProjects,
      en.tabRoles,
      en.tabSessions,
      en.tabTime,
      en.tabLimits,
    ]);

    showTab(en.tabProjects);
    expect(screen.getByRole("heading", { name: en.byProject })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: en.byRole })).toBeNull();
    expect(screen.queryByText("Fix the bug")).toBeNull();

    showTab(en.tabRoles);
    expect(screen.getByRole("heading", { name: en.byRole })).toBeTruthy();
    expect(screen.getByText(en.helperCalls)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: en.byProject })).toBeNull();

    showTab(en.tabSessions);
    expect(
      screen.getByRole("heading", { name: en.expensiveSessions }),
    ).toBeTruthy();
    expect(screen.getByText("Fix the bug")).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: en.byProject })).toBeNull();
    expect(screen.queryByRole("heading", { name: en.byRole })).toBeNull();
  });

  it("shows agent time on Time, with the range but without the measure", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabTime);
    expect(screen.getByText(en.timeHero)).toBeInTheDocument();
    expect(screen.getByText(en.leadTime)).toBeInTheDocument();
    expect(screen.getByRole("radiogroup", { name: en.range })).toBeTruthy();
    expect(screen.queryByRole("radiogroup", { name: en.measure })).toBeNull();
    // Hero, the agent figure and the chart's table.
    expect(screen.getAllByText("4 h 11 min")).toHaveLength(3);
    expect(screen.getByText("5 h 41 min")).toBeInTheDocument();
    expect(screen.getByText("2 min 40 s")).toBeInTheDocument();
    expect(screen.getByText("Session time 1 h 11 min")).toBeInTheDocument();
    expect(
      // getByText folds the en spaces around the middot into plain ones.
      screen.getByText(
        "2 sessions, 1 merged · session time minus waiting for you",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: en.longestSessions }),
    ).toBeTruthy();
    expect(screen.getAllByText("Fix the bug")).toHaveLength(2);
    expect(screen.getByText(en.deletedSession)).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: "3 h working, 45 min waiting" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("group", { name: "Daily session time" }),
    ).toBeTruthy();
    expect(usageCalls(calls)).toBe(1);
  });

  it("shows no session median on Time when no session merged", async () => {
    const report = base();
    routeFetch(
      routes({
        ...report,
        time: {
          ...report.time,
          mergedSessions: 0,
          medianSessionAgentMs: 0,
          medianSessionMs: 0,
        },
      }),
    );
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabTime);
    const tile = screen.getByText(en.tileSessionAgent).parentElement!;
    expect(within(tile).getByText(en.none)).toBeInTheDocument();
    expect(within(tile).getByText(en.tileSessionNone)).toBeInTheDocument();
    expect(within(tile).queryByText(/session time/i)).toBeNull();
  });

  it("restores a stored Time tab and falls back to Overview for an unknown one", async () => {
    localStorage.setItem(STORAGE, JSON.stringify({ tab: "time" }));
    routeFetch(routes(base()));
    const view = render(<UsagePage />);
    await screen.findByText(en.timeHero);
    view.unmount();
    localStorage.setItem(STORAGE, JSON.stringify({ tab: "gone" }));
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
  });

  it("says the window is empty on Time when no session held a status", async () => {
    const report = base();
    routeFetch(
      routes({
        ...report,
        time: { ...report.time, agentMs: 0, waitingMs: 0, longest: [] },
      }),
    );
    localStorage.setItem(STORAGE, JSON.stringify({ tab: "time" }));
    render(<UsagePage />);
    await screen.findByText(en.empty);
    expect(screen.queryByText(en.timeHero)).toBeNull();
  });

  it("shows Limits without range controls, with its own read", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(limitCalls(calls)).toBe(0);
    showTab(en.tabLimits);
    await screen.findByText(en.limitFiveHour);
    expect(screen.queryByRole("radiogroup", { name: en.range })).toBeNull();
    expect(limitCalls(calls)).toBe(1);
    expect(usageCalls(calls)).toBe(1);
  });
});
