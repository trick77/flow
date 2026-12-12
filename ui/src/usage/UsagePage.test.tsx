import { fireEvent, render, screen } from "@testing-library/react";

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
import { total } from "./report";
import { UsagePage } from "./UsagePage";

const en = resources.en.usage;

const STORAGE = "flow:usage-page:v1";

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
