import { act, render, screen, within } from "@testing-library/react";

import type { UsageLimit, UsageLimits } from "../api/types.gen";
import { formatDateTime, formatShare } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { LimitsTab } from "./LimitsTab";

const en = resources.en.usage;
const errors = resources.en.errors;

const MIN = 60_000;
// 11.12.2026 12:00 local.
const NOW = new Date(2026, 11, 11, 12, 0).getTime();
const iso = (t: number) => new Date(t).toISOString();

function limit(over: Partial<UsageLimit> = {}): UsageLimit {
  return {
    provider: "claude",
    limitType: "five_hour",
    status: "allowed",
    changedAt: iso(NOW - 3 * MIN),
    utilization: 0.34,
    resetsAt: iso(new Date(2026, 11, 11, 16, 0).getTime()),
    ...over,
  };
}

function answer(over: Partial<UsageLimits> = {}): UsageLimits {
  return {
    limits: [limit({ limitType: "seven_day", utilization: 0.59 }), limit()],
    history: [],
    ...over,
  };
}

const limitCalls = (calls: { url: string }[]) =>
  calls.filter((c) => c.url === "/api/usage/limits").length;

let hidden = false;

beforeAll(() => {
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
});

afterEach(() => {
  hidden = false;
  vi.unstubAllGlobals();
});

describe("LimitsTab", () => {
  it("shows a row per limit, five-hour first", async () => {
    routeFetch({ "GET /api/usage/limits": json(200, answer()) });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitFiveHour);
    const [five, week] = [...container.querySelectorAll(".up-lim-row")];
    expect(within(five as HTMLElement).getByRole("meter")).toHaveAttribute(
      "aria-valuenow",
      "0.34",
    );
    expect(
      within(week as HTMLElement).getByText(formatShare(0.59)),
    ).toBeInTheDocument();
    expect(screen.queryByRole("group")).toBeNull();
  });

  it("draws the chart from the history, 0 after a reset that passed", async () => {
    const at = (h: number) => NOW + h * 60 * MIN;
    routeFetch({
      "GET /api/usage/limits": json(200, {
        limits: [],
        history: [
          {
            provider: "claude",
            limitType: "five_hour",
            at: iso(at(-4)),
            utilization: 0.85,
            resetsAt: iso(at(-1)),
          },
        ],
      }),
    });
    render(<LimitsTab now={NOW} />);
    expect(
      await screen.findByRole("group", { name: en.limitsChartTitle }),
    ).toBeInTheDocument();
    const table = screen.getByRole("table", { name: en.limitsChartTitle });
    const row = (h: number, v: number) =>
      formatDateTime(new Date(at(h))) + formatShare(v);
    expect(
      within(table)
        .getAllByRole("row")
        .slice(1)
        .map((r) => r.textContent),
    ).toEqual([row(-4, 0.85), row(-1, 0)]);
  });

  it("leaves the overage credits out and names Fable's weekly window", async () => {
    const point = (limitType: string, utilization: number) => ({
      provider: "claude",
      limitType,
      at: iso(NOW - 60 * MIN),
      utilization,
    });
    routeFetch({
      "GET /api/usage/limits": json(200, {
        limits: [
          limit(),
          limit({ limitType: "seven_day_overage_included", utilization: 0.71 }),
          limit({ limitType: "overage", utilization: 0.12 }),
        ],
        history: [
          point("five_hour", 0.2),
          point("seven_day_overage_included", 0.7),
          point("overage", 0.1),
        ],
      }),
    });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitFiveHour, { selector: ".nm" });
    const rows = [...container.querySelectorAll(".up-lim-row")];
    expect(rows).toHaveLength(2);
    const fable = rows[1] as HTMLElement;
    expect(within(fable).getByText(en.limitSevenDayFable)).toBeInTheDocument();
    expect(within(fable).getByText(formatShare(0.71))).toBeInTheDocument();
    expect(screen.queryByText("seven_day_overage_included")).toBeNull();
    expect(screen.queryByText("overage")).toBeNull();
    expect(screen.queryByText(formatShare(0.12))).toBeNull();
    const table = screen.getByRole("table", { name: en.limitsChartTitle });
    const headers = within(table)
      .getAllByRole("columnheader")
      .map((h) => h.textContent);
    expect(headers).toContain(en.limitSevenDayFable);
    expect(headers).not.toContain("overage");
    expect(
      [...container.querySelectorAll(".up-lim-legend > span")].map(
        (s) => s.textContent,
      ),
    ).toEqual([en.limitFiveHour, en.limitSevenDayFable, en.limitLine]);
  });

  it("reads again every minute while visible, through errors, until unmounted", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routeFetch({
        "GET /api/usage/limits": [
          json(200, answer()),
          json(500, { code: "internal" }),
          json(
            200,
            answer({ limits: [limit({ utilization: 0.5 })], history: [] }),
          ),
        ],
      });
      let view!: ReturnType<typeof render>;
      await act(async () => {
        view = render(<LimitsTab now={NOW} />);
      });
      await screen.findByText(formatShare(0.34));

      await act(async () => {
        vi.advanceTimersByTime(60_000);
      });
      // The failure shows, the last good answer stays.
      expect(await screen.findByRole("alert")).toHaveTextContent(
        errors.internal,
      );
      expect(screen.getByText(formatShare(0.34))).toBeInTheDocument();

      hidden = true;
      await act(async () => {
        vi.advanceTimersByTime(180_000);
      });
      expect(limitCalls(calls)).toBe(2);

      hidden = false;
      await act(async () => {
        vi.advanceTimersByTime(60_000);
      });
      await screen.findByText(formatShare(0.5));
      expect(screen.queryByRole("alert")).toBeNull();

      view.unmount();
      await act(async () => {
        vi.advanceTimersByTime(180_000);
      });
      expect(limitCalls(calls)).toBe(3);
    } finally {
      vi.useRealTimers();
    }
  });
});
