import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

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

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: false,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [
        { id: "claude-fable-5-2", label: "Fable 5.2" },
        { id: "claude-opus-5-5", label: "Opus 5.5" },
        { id: "claude-sonnet-5-5", label: "Sonnet 5.5" },
        { id: "claude-haiku-5-5", label: "Haiku 5.5" },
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
        steer: true,
      },
      models: [{ id: "z/free", label: "Free" }],
    },
  ],
  modes: [],
};

function base(over: Partial<UsageReport> = {}): UsageReport {
  const fable = {
    provider: "claude",
    model: "claude-fable-5-2",
    turns: 10,
    usage: tok(1000, 2000, 3000, 4000),
    costUsd: 12.5,
  };
  const opus = {
    provider: "claude",
    model: "claude-opus-5-5",
    turns: 4,
    usage: tok(100, 200, 300, 400),
    costUsd: 5.25,
  };
  const free = {
    provider: "opencode",
    model: "z/free",
    turns: 1,
    usage: tok(50, 60, 0, 0),
  };
  const models = [fable, opus, free];
  const usage = tok(models.reduce((n, m) => n + total(m.usage), 0));
  return {
    from: "2026-11-10T00:00:00+01:00",
    to: "2026-12-10T00:00:00+01:00",
    days: 30,
    timeZone: "Europe/Zurich",
    totals: { turns: 15, sessions: 3, usage, costUsd: 17.75 },
    models,
    daily: [
      {
        day: "2026-11-10",
        models: [{ ...opus, usage: opus.usage }],
      },
      {
        day: "2026-12-09",
        models: [
          { ...fable, usage: fable.usage },
          { ...free, usage: free.usage },
        ],
      },
    ],
    projects: [
      { projectId: "p1", name: "flow", usage: fable.usage, costUsd: 12.5 },
      { projectId: "", usage: opus.usage, costUsd: 5.25 },
    ],
    roles: [
      { role: "standard", usage: fable.usage, costUsd: 12.5 },
      { role: "orchestrator", usage: opus.usage, costUsd: 5.25 },
    ],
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
      {
        sessionId: "s2",
        projectId: "p1",
        provider: "claude",
        model: "claude-opus-5-5",
        turns: 4,
        usage: opus.usage,
        archived: false,
        deleted: true,
        costUsd: 5.25,
      },
      {
        sessionId: "s3",
        projectId: "",
        provider: "opencode",
        model: "z/free",
        turns: 1,
        usage: free.usage,
        archived: false,
        deleted: false,
      },
    ],
    ...over,
  };
}

function routes(report: UsageReport) {
  return {
    "GET /api/agents": json(200, catalog),
    "GET /api/usage": json(200, report),
    "GET /api/usage/limits": json(200, limits),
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

// showTab selects a tab by its label.
function showTab(name: string) {
  fireEvent.click(screen.getByRole("tab", { name }));
}

// usageCalls counts the report's reads; limitCalls the limits'.
const usageCalls = (calls: { url: string }[]) =>
  calls.filter((c) => c.url.startsWith("/api/usage?")).length;
const limitCalls = (calls: { url: string }[]) =>
  calls.filter((c) => c.url === "/api/usage/limits").length;

function deferred(body: unknown) {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  return {
    response: new Response(stream, {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
    release() {
      controller.enqueue(new TextEncoder().encode(JSON.stringify(body)));
      controller.close();
    },
  };
}

afterEach(() => {
  localStorage.removeItem(STORAGE);
  resetCatalog();
  vi.unstubAllGlobals();
});

beforeEach(() => {
  resetCatalog();
});

describe("UsagePage", () => {
  it("asks for thirty days first", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findAllByText(formatCompact(total(base().totals.usage)));
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "/api/usage?days=30",
    );
    expect(screen.getByRole("radio", { name: "30d" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("keeps the old report until the new range answers", async () => {
    const thirty = base();
    const seven = base({
      days: 7,
      totals: {
        turns: 1,
        sessions: 1,
        usage: tok(123_456_789),
        costUsd: 0.01,
      },
      models: [],
      daily: [],
      projects: [],
      roles: [],
      helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
      sessions: [],
    });
    const later = deferred(seven);
    const calls = routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": [json(200, thirty), later.response],
    });
    render(<UsagePage />);
    await screen.findAllByText(formatCompact(total(thirty.totals.usage)));
    fireEvent.click(screen.getByRole("radio", { name: "7d" }));
    expect(calls.some((c) => c.url.includes("days=7"))).toBe(true);
    expect(
      screen.getAllByText(formatCompact(total(thirty.totals.usage))).length,
    ).toBeGreaterThan(0);
    later.release();
    await screen.findAllByText(formatCompact(123_456_789));
    expect(screen.getByRole("radio", { name: "7d" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("moves the range selection and focus with the arrow keys", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    const thirty = screen.getByRole("radio", { name: "30d" });
    thirty.focus();
    fireEvent.keyDown(thirty, { key: "ArrowRight" });
    const ninety = screen.getByRole("radio", { name: "90d" });
    expect(ninety).toHaveAttribute("aria-checked", "true");
    expect(ninety).toHaveFocus();
  });

  it("switches the hero, the chart heading and the figures to cost", async () => {
    const report = base();
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    fireEvent.click(screen.getByRole("radio", { name: en.measureCost }));
    expect(screen.getByText(en.heroCost)).toBeInTheDocument();
    expect(screen.getByText(en.dailyCost)).toBeInTheDocument();
    expect(
      screen.getAllByText(formatUsd(report.totals.costUsd ?? 0)).length,
    ).toBeGreaterThan(0);
  });

  it("shows the day table under the Day toggle", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    fireEvent.click(screen.getByRole("radio", { name: en.breakdownDay }));
    const region = screen.getByRole("region", { name: en.dayTable });
    expect(within(region).getByRole("table")).toBeInTheDocument();
    expect(within(region).getByText(en.colDay)).toBeInTheDocument();
  });

  it("opens a model's dialog and gives focus back on Escape", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    const open = screen.getByRole("button", { name: /Open Opus 5.5/ });
    open.focus();
    fireEvent.click(open);
    const dialog = screen.getByRole("dialog", { name: "Opus 5.5" });
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(open).toHaveFocus();
  });

  it("says so for an empty window", async () => {
    const empty = base({
      totals: { turns: 0, sessions: 0, usage: tok() },
      models: [],
      daily: [],
      projects: [],
      roles: [],
      helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
      sessions: [],
    });
    routeFetch(routes(empty));
    render(<UsagePage />);
    await screen.findByText(en.empty);
    expect(
      screen.getByRole("radiogroup", { name: en.range }),
    ).toBeInTheDocument();
  });

  it("shows the errors namespace text when the request fails", async () => {
    routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": json(500, { code: "internal" }),
    });
    render(<UsagePage />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(resources.en.errors.internal);
  });

  it("restores the stored range and measure", async () => {
    localStorage.setItem(STORAGE, JSON.stringify({ days: 7, measure: "cost" }));
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroCost);
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "days=7",
    );
    expect(screen.getByRole("radio", { name: en.measureCost })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("falls back to the defaults for garbage in storage", async () => {
    localStorage.setItem(STORAGE, "not json");
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "days=30",
    );
    expect(screen.getByRole("radio", { name: "30d" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("has no Subagents row and shows an en dash for a model without cost", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    expect(screen.queryByText(/Subagents/)).toBeNull();
    const open = screen.getByRole("button", { name: /Open Free/ });
    const row = open.closest("tr") as HTMLElement;
    expect(within(row).getByText(en.none)).toBeInTheDocument();
  });

  it("retries the selected range after a failure", async () => {
    const report = base();
    routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": [json(500, { code: "internal" }), json(200, report)],
    });
    render(<UsagePage />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("radio", { name: "30d" }));
    await screen.findByText(en.heroTokens);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("colours a session by its provider and model, not by the model alone", async () => {
    const report = base();
    const haiku = {
      usage: tok(10, 20, 30, 40),
      turns: 1,
      costUsd: 1,
    };
    report.models = [
      ...report.models,
      { provider: "claude", model: "claude-haiku-5-5", ...haiku },
      { provider: "opencode", model: "claude-haiku-5-5", ...haiku },
    ];
    report.sessions = [
      {
        sessionId: "a",
        projectId: "p1",
        provider: "claude",
        title: "Claude one",
        model: "claude-haiku-5-5",
        turns: 1,
        usage: haiku.usage,
        archived: false,
        deleted: false,
        costUsd: 1,
      },
      {
        sessionId: "b",
        projectId: "p1",
        provider: "opencode",
        title: "OpenCode one",
        model: "claude-haiku-5-5",
        turns: 1,
        usage: haiku.usage,
        archived: false,
        deleted: false,
        costUsd: 1,
      },
    ];
    routeFetch(routes(report));
    render(<UsagePage />);
    showTab(en.tabSessions);
    await screen.findByText("Claude one");
    const dot = (title: string) =>
      (
        screen.getByText(title).closest(".up-sess-row") as HTMLElement
      ).querySelector(".up-dot") as HTMLElement;
    expect(dot("Claude one").style.getPropertyValue("--dot")).toBe(
      "var(--color-series-4)",
    );
    expect(dot("OpenCode one").style.getPropertyValue("--dot")).not.toBe(
      dot("Claude one").style.getPropertyValue("--dot"),
    );
  });

  it("names a helper model by the server's label, else by its id", async () => {
    const report = base();
    const helper = { usage: tok(10, 5), turns: 0, costUsd: 0.5 };
    report.models = [
      ...report.models,
      {
        provider: "zai",
        model: "glm-5.3-flash",
        label: "GLM 5.3 Flash",
        ...helper,
      },
      { provider: "openai", model: "mini", ...helper },
    ];
    routeFetch(routes(report));
    render(<UsagePage />);
    showTab(en.tabModels);
    const opener = await screen.findByRole("button", {
      name: /Open GLM 5.3 Flash/,
    });
    expect(screen.queryByText("glm-5.3-flash")).toBeNull();
    expect(screen.getByRole("button", { name: /Open mini/ })).toBeTruthy();
    fireEvent.click(opener);
    expect(
      screen.getByRole("dialog", { name: "GLM 5.3 Flash" }),
    ).toBeInTheDocument();
  });

  it("clears another range's report when the new read fails", async () => {
    routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": [json(200, base()), json(500, { code: "internal" })],
    });
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    fireEvent.click(screen.getByRole("radio", { name: "7d" }));
    await screen.findByRole("alert");
    expect(screen.queryByText(en.heroTokens)).toBeNull();
    expect(screen.getByRole("radio", { name: "7d" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("closes on Escape after a click on plain text and traps Tab", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    const opener = screen.getByRole("button", { name: /Open Opus 5.5/ });
    opener.focus();
    fireEvent.click(opener);
    const dialog = screen.getByRole("dialog", { name: "Opus 5.5" });
    fireEvent.mouseDown(within(dialog).getByText(en.statTokens));
    expect(dialog).toHaveFocus();
    fireEvent.keyDown(document, { key: "Tab" });
    expect(dialog.contains(document.activeElement)).toBe(true);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveFocus();
  });

  it("labels an empty model id as unknown everywhere", async () => {
    const unknown = {
      provider: "opencode",
      model: "",
      turns: 1,
      usage: tok(10),
      costUsd: 1,
    };
    const report = base({
      models: [unknown],
      daily: [{ day: "2026-12-09", models: [unknown] }],
      sessions: [
        {
          sessionId: "s9",
          projectId: "p1",
          provider: "opencode",
          model: "",
          turns: 1,
          usage: unknown.usage,
          archived: false,
          deleted: false,
          costUsd: 1,
        },
      ],
    });
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(screen.getAllByText(en.unknownModel).length).toBeGreaterThan(0);
    showTab(en.tabModels);
    const open = screen.getByRole("button", { name: /Open Unknown model/ });
    fireEvent.click(open);
    expect(
      screen.getByRole("dialog", { name: en.unknownModel }),
    ).toBeInTheDocument();
    fireEvent.keyDown(document, { key: "Escape" });
    fireEvent.click(screen.getByRole("radio", { name: en.breakdownDay }));
    const region = screen.getByRole("region", { name: en.dayTable });
    expect(within(region).getByText(en.unknownModel)).toBeInTheDocument();
  });

  it("shows no cost as a dash, without a bar or a share", async () => {
    const report = base({
      projects: [
        { projectId: "p1", name: "Costed", usage: tok(10), costUsd: 2 },
        { projectId: "p2", name: "No cost", usage: tok(20) },
      ],
      helpers: { calls: 1, inputTokens: 10, outputTokens: 2 },
    });
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    fireEvent.click(screen.getByRole("radio", { name: en.measureCost }));
    showTab(en.tabSessions);
    const row = screen
      .getByText("No cost")
      .closest(".up-rank-row") as HTMLElement;
    expect(within(row).getByText(en.none)).toBeInTheDocument();
    expect(row.querySelector(".up-rank-track span")).toHaveStyle({
      width: "0%",
    });
    expect(row.querySelector(".up-rank-sub")?.textContent).toBe("");
    const helper = screen
      .getByText(en.helperCalls)
      .closest(".up-rank-row") as HTMLElement;
    expect(within(helper).getByText(en.none)).toBeInTheDocument();
  });

  it("scales the Helper calls bar on the roles' shared peak", async () => {
    const report = base({
      roles: [
        { role: "standard", usage: tok(2_000_000) },
        { role: "orchestrator", usage: tok(1_000_000) },
      ],
      helpers: { calls: 1, inputTokens: 4_000_000, outputTokens: 0 },
    });
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabSessions);
    const bars = (label: string) =>
      (
        screen.getByText(label).closest(".up-rank-row") as HTMLElement
      ).querySelector(".up-rank-track span") as HTMLElement;
    expect(bars(en.roleStandard)).toHaveStyle({ width: "50%" });
    expect(bars(en.helperCalls)).toHaveStyle({ width: "100%" });
  });

  it("follows the wide breakpoint for the chart height", async () => {
    let wide = false;
    const listeners = new Set<() => void>();
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: wide,
      media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }));
    class ResizeObserverStub {
      private readonly cb: () => void;
      constructor(cb: () => void) {
        this.cb = cb;
      }
      observe(el: Element) {
        Object.defineProperty(el, "clientHeight", {
          configurable: true,
          value: 500,
        });
        this.cb();
      }
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", ResizeObserverStub);
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    const svg = () => document.querySelector(".up-chart svg");
    await waitFor(() => expect(svg()?.getAttribute("height")).toBe("264"));
    act(() => {
      wide = true;
      listeners.forEach((fn) => fn());
    });
    await waitFor(() => expect(svg()?.getAttribute("height")).toBe("468"));
  });

  it("puts the provider on a day column whose model label repeats", async () => {
    const one = {
      provider: "claude",
      model: "claude-sonnet-5-5",
      turns: 1,
      usage: tok(10),
      costUsd: 1,
    };
    const two = { ...one, provider: "opencode" };
    const report = base({
      models: [one, two],
      daily: [{ day: "2026-12-09", models: [one, two] }],
    });
    routeFetch(routes(report));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    fireEvent.click(screen.getByRole("radio", { name: en.breakdownDay }));
    const region = screen.getByRole("region", { name: en.dayTable });
    expect(
      within(region).getByText("Sonnet 5.5 (Claude Code)"),
    ).toBeInTheDocument();
    expect(
      within(region).getByText("Sonnet 5.5 (OpenCode)"),
    ).toBeInTheDocument();
  });

  it("opens on Overview: hero and totals, no breakdown", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(screen.getByRole("tab", { name: en.tabOverview })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(screen.getByRole("heading", { name: en.totals })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: en.breakdown })).toBeNull();
    const panel = screen.getByRole("tabpanel");
    expect(panel).toHaveAttribute(
      "aria-labelledby",
      screen.getByRole("tab", { name: en.tabOverview }).id,
    );
  });

  it("shows the breakdown on Models and hides the totals", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabModels);
    const models = screen.getByRole("tab", { name: en.tabModels });
    expect(models).toHaveAttribute("aria-selected", "true");
    expect(models).toHaveAttribute("tabIndex", "0");
    expect(screen.getByRole("tab", { name: en.tabOverview })).toHaveAttribute(
      "tabIndex",
      "-1",
    );
    expect(screen.getByRole("heading", { name: en.breakdown })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: en.totals })).toBeNull();
    expect(screen.queryByText(en.heroTokens)).toBeNull();
    expect(screen.getByRole("tabpanel")).toHaveAttribute(
      "aria-labelledby",
      models.id,
    );
  });

  it("moves between tabs with the arrow keys, Home and End", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    const tab = (name: string) => screen.getByRole("tab", { name });
    const expectOn = (name: string) => {
      expect(tab(name)).toHaveAttribute("aria-selected", "true");
      expect(tab(name)).toHaveFocus();
    };
    tab(en.tabOverview).focus();
    fireEvent.keyDown(tab(en.tabOverview), { key: "ArrowRight" });
    expectOn(en.tabModels);
    expect(screen.getByRole("heading", { name: en.breakdown })).toBeTruthy();
    fireEvent.keyDown(tab(en.tabModels), { key: "End" });
    expectOn(en.tabLimits);
    fireEvent.keyDown(tab(en.tabLimits), { key: "Home" });
    expectOn(en.tabOverview);
    fireEvent.keyDown(tab(en.tabOverview), { key: "ArrowLeft" });
    expectOn(en.tabLimits);
    fireEvent.keyDown(tab(en.tabLimits), { key: "ArrowRight" });
    expectOn(en.tabOverview);
    await screen.findByText(en.heroTokens);
  });

  it("has four tabs, Limits last", async () => {
    routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual([
      en.tabOverview,
      en.tabModels,
      en.tabSessions,
      en.tabLimits,
    ]);
  });

  it("shows Limits without range and measure, with its own read", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(usageCalls(calls)).toBe(1);
    expect(limitCalls(calls)).toBe(0);
    showTab(en.tabLimits);
    await screen.findByText(en.limitFiveHour);
    expect(screen.queryByRole("radiogroup", { name: en.range })).toBeNull();
    expect(screen.queryByRole("radiogroup", { name: en.measure })).toBeNull();
    expect(screen.queryByText(en.heroTokens)).toBeNull();
    expect(limitCalls(calls)).toBe(1);
    showTab(en.tabOverview);
    await screen.findByText(en.heroTokens);
    expect(
      screen.getByRole("radiogroup", { name: en.range }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("radiogroup", { name: en.measure }),
    ).toBeInTheDocument();
    expect(usageCalls(calls)).toBe(1);
    expect(limitCalls(calls)).toBe(1);
  });

  it("keeps the report's failure off the Limits tab", async () => {
    routeFetch({
      ...routes(base()),
      "GET /api/usage": json(500, { code: "internal" }),
    });
    render(<UsagePage />);
    await screen.findByRole("alert");
    showTab(en.tabLimits);
    await screen.findByText(en.limitFiveHour);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("restores a stored Limits tab", async () => {
    localStorage.setItem(STORAGE, JSON.stringify({ tab: "limits" }));
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.limitFiveHour);
    expect(screen.getByRole("tab", { name: en.tabLimits })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(screen.queryByRole("radiogroup", { name: en.range })).toBeNull();
    expect(limitCalls(calls)).toBe(1);
  });

  it("restores the stored tab on remount", async () => {
    routeFetch(routes(base()));
    const { unmount } = render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    showTab(en.tabSessions);
    await waitFor(() =>
      expect(JSON.parse(localStorage.getItem(STORAGE) ?? "{}")).toMatchObject({
        tab: "sessions",
      }),
    );
    unmount();
    render(<UsagePage />);
    await screen.findByRole("heading", { name: en.byProject });
    expect(screen.getByRole("tab", { name: en.tabSessions })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("falls back to Overview for an unknown stored tab", async () => {
    localStorage.setItem(
      STORAGE,
      JSON.stringify({ days: 7, measure: "cost", tab: "nope" }),
    );
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroCost);
    expect(screen.getByRole("tab", { name: en.tabOverview })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(calls.find((c) => c.url.includes("/api/usage"))?.url).toContain(
      "days=7",
    );
  });

  it("switches tabs without asking for the report again", async () => {
    const calls = routeFetch(routes(base()));
    render(<UsagePage />);
    await screen.findByText(en.heroTokens);
    expect(usageCalls(calls)).toBe(1);
    showTab(en.tabModels);
    showTab(en.tabSessions);
    showTab(en.tabOverview);
    await screen.findByText(en.heroTokens);
    expect(usageCalls(calls)).toBe(1);
  });

  it("keeps the tabs and controls while loading and on error", async () => {
    const later = deferred({ code: "internal" });
    routeFetch({
      "GET /api/agents": json(200, catalog),
      "GET /api/usage": new Response(later.response.body, { status: 500 }),
    });
    render(<UsagePage />);
    const panel = screen.getByRole("tabpanel");
    // The note waits out the reveal grace: a quick answer never flashes it.
    expect(within(panel).queryByText(en.loading)).toBeNull();
    expect(await within(panel).findByText(en.loading)).toBeInTheDocument();
    expect(screen.getByRole("tablist", { name: en.tabs })).toBeInTheDocument();
    expect(
      screen.getByRole("radiogroup", { name: en.range }),
    ).toBeInTheDocument();
    later.release();
    const alert = await screen.findByRole("alert");
    expect(screen.getByRole("tabpanel").contains(alert)).toBe(true);
    expect(screen.getByRole("tablist", { name: en.tabs })).toBeInTheDocument();
    expect(
      screen.getByRole("radiogroup", { name: en.measure }),
    ).toBeInTheDocument();
  });
});
