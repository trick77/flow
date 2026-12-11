import { act, render, screen, within } from "@testing-library/react";

import type { UsageLimit, UsageLimits } from "../api/types.gen";
import {
  formatAgo,
  formatDateTime,
  formatShare,
  formatTime,
} from "../i18n/format";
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

const weeklyReset = new Date(2026, 11, 14, 8, 0);

function answer(over: Partial<UsageLimits> = {}): UsageLimits {
  return {
    limits: [
      limit({
        limitType: "seven_day",
        status: "allowed_warning",
        utilization: 0.59,
        resetsAt: weeklyReset.toISOString(),
      }),
      limit(),
    ],
    history: [],
    ...over,
  };
}

const rows = (container: HTMLElement) =>
  [...container.querySelectorAll(".up-lim-row")] as HTMLElement[];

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
  it("shows a row per limit, five-hour first, with reset and report", async () => {
    routeFetch({ "GET /api/usage/limits": json(200, answer()) });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitFiveHour);
    expect(
      screen.getByRole("heading", { name: en.limitsHeading }),
    ).toBeInTheDocument();
    const [five, week] = rows(container);
    expect(within(five).getByText(en.limitFiveHour)).toBeInTheDocument();
    expect(within(five).getByText(formatShare(0.34))).toBeInTheDocument();
    expect(within(five).getByRole("meter")).toHaveAttribute(
      "aria-valuenow",
      "0.34",
    );
    const reported = en.limitUnchanged.replace(
      "{{duration}}",
      formatAgo(3 * MIN) ?? "",
    );
    expect(reported).toBe("unchanged for 3m");
    const resets = (time: string) => en.limitResets.replace("{{time}}", time);
    // Resets today: the time alone.
    expect(five.querySelector(".sub")?.textContent).toBe(
      resets(formatTime(new Date(2026, 11, 11, 16, 0))) +
        en.limitSep +
        reported,
    );
    expect(within(week).getByText(en.limitSevenDay)).toBeInTheDocument();
    expect(within(week).getByText(formatShare(0.59))).toBeInTheDocument();
    // Resets another day: date and time.
    expect(week.querySelector(".sub")?.textContent).toBe(
      resets(formatDateTime(weeklyReset)) + en.limitSep + reported,
    );
    expect(screen.getByText(en.limitsNote)).toBeInTheDocument();
  });

  it("keeps the server's order after the leading windows", async () => {
    routeFetch({
      "GET /api/usage/limits": json(
        200,
        answer({
          limits: [
            limit({ limitType: "overage" }),
            limit({ limitType: "seven_day" }),
            limit({ limitType: "seven_day_opus" }),
            limit({ limitType: "five_hour" }),
            limit({ limitType: "seven_day_sonnet" }),
            limit({ limitType: "seven_day_overage_included" }),
          ],
        }),
      ),
    });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitFiveHour);
    expect(
      rows(container).map((r) => r.querySelector(".nm")?.textContent),
    ).toEqual([
      en.limitFiveHour,
      en.limitSevenDay,
      en.limitOverage,
      en.limitSevenDayOpus,
      en.limitSevenDaySonnet,
      en.limitSevenDayOverage,
    ]);
  });

  it("names an unknown type by its code and shows a dash without a value", async () => {
    routeFetch({
      "GET /api/usage/limits": json(
        200,
        answer({
          limits: [
            limit({
              limitType: "tokens_daily",
              utilization: undefined,
              resetsAt: undefined,
              changedAt: iso(NOW - 10_000),
            }),
          ],
        }),
      ),
    });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText("tokens_daily");
    const [row] = rows(container);
    expect(within(row).getByText(en.none)).toBeInTheDocument();
    expect(within(row).queryByRole("meter")).toBeNull();
    // No reset: only the change, under a minute ago.
    expect(row.querySelector(".sub")?.textContent).toBe(en.limitChangedNow);
  });

  it("says when a limit is reached", async () => {
    routeFetch({
      "GET /api/usage/limits": json(
        200,
        answer({
          limits: [limit({ status: "rejected", utilization: 1 })],
        }),
      ),
    });
    const { container } = render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitReached);
    const [row] = rows(container);
    expect(within(row).getByText(en.limitReached)).toHaveClass("up-lim-hit");
  });

  it("adds nothing for a warning", async () => {
    routeFetch({ "GET /api/usage/limits": json(200, answer()) });
    render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitSevenDay);
    expect(screen.queryByText(en.limitReached)).toBeNull();
  });

  it("says so when nothing was reported", async () => {
    routeFetch({
      "GET /api/usage/limits": json(200, { limits: [], history: [] }),
    });
    render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitsEmpty);
    expect(screen.queryByText(en.limitsHeading)).toBeNull();
  });

  it("shows the errors namespace text when the read fails", async () => {
    routeFetch({
      "GET /api/usage/limits": json(500, { code: "internal" }),
    });
    render(<LimitsTab now={NOW} />);
    expect(await screen.findByRole("alert")).toHaveTextContent(errors.internal);
  });

  it("draws the utilisation chart from the history", async () => {
    const at = (h: number) => iso(NOW - h * 60 * MIN);
    routeFetch({
      "GET /api/usage/limits": json(
        200,
        answer({
          history: [
            {
              provider: "claude",
              limitType: "seven_day",
              at: at(48),
              utilization: 0.2,
            },
            {
              provider: "claude",
              limitType: "seven_day_opus",
              at: at(24),
              utilization: 0.4,
            },
            {
              provider: "claude",
              limitType: "seven_day",
              at: at(2),
              utilization: 0.59,
            },
          ],
        }),
      ),
    });
    const { container } = render(<LimitsTab now={NOW} />);
    const chart = await screen.findByRole("group", {
      name: en.limitsChartTitle,
    });
    expect(chart).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: en.limitsChart }),
    ).toBeInTheDocument();
    // The legend names the series and the limit.
    const legend = container.querySelector(".up-lim-legend");
    expect(legend?.textContent).toBe(
      en.limitSevenDay + en.limitSevenDayOpus + en.limitLine,
    );
    const table = screen.getByRole("table", { name: en.limitsChartTitle });
    const lines = within(table)
      .getAllByRole("row")
      .map((r) => r.textContent);
    expect(lines.slice(1)).toEqual([
      formatDateTime(new Date(NOW - 48 * 60 * MIN)) +
        formatShare(0.2) +
        en.none,
      formatDateTime(new Date(NOW - 24 * 60 * MIN)) +
        formatShare(0.2) +
        formatShare(0.4),
      formatDateTime(new Date(NOW - 2 * 60 * MIN)) +
        formatShare(0.59) +
        formatShare(0.4),
    ]);
    // Only the first series is solid.
    expect(
      container.querySelector('[data-series="claude/seven_day"] .sys-line'),
    ).not.toHaveClass("dashed");
    expect(
      container.querySelector(
        '[data-series="claude/seven_day_opus"] .sys-line',
      ),
    ).toHaveClass("dashed");
  });

  describe("a window's reset", () => {
    const at = (h: number) => NOW + h * 60 * MIN;
    const report = (h: number, utilization: number, resetsH?: number) => ({
      provider: "claude",
      limitType: "five_hour",
      at: iso(at(h)),
      utilization,
      resetsAt: resetsH === undefined ? undefined : iso(at(resetsH)),
    });
    // chartRows are the hidden table's rows: time and value.
    async function chartRows(history: UsageLimits["history"]) {
      routeFetch({
        "GET /api/usage/limits": json(200, { limits: [], history }),
      });
      render(<LimitsTab now={NOW} />);
      const table = await screen.findByRole("table", {
        name: en.limitsChartTitle,
      });
      return within(table)
        .getAllByRole("row")
        .slice(1)
        .map((r) => r.textContent);
    }
    const row = (h: number, v: number) =>
      formatDateTime(new Date(at(h))) + formatShare(v);

    it("ends a held value at a reset that passed: 0 from then on", async () => {
      expect(await chartRows([report(-4, 0.85, -1)])).toEqual([
        row(-4, 0.85),
        row(-1, 0),
      ]);
    });

    it("holds the value up to now while the reset lies ahead", async () => {
      expect(await chartRows([report(-4, 0.85, 1)])).toEqual([row(-4, 0.85)]);
    });

    it("follows a report that came after the reset", async () => {
      expect(
        await chartRows([report(-4, 0.85, -2), report(-1, 0.1, 3)]),
      ).toEqual([row(-4, 0.85), row(-2, 0), row(-1, 0.1)]);
    });
  });

  it("leaves the chart out without history", async () => {
    routeFetch({ "GET /api/usage/limits": json(200, answer()) });
    render(<LimitsTab now={NOW} />);
    await screen.findByText(en.limitFiveHour);
    expect(screen.queryByRole("group")).toBeNull();
    expect(screen.queryByText(en.limitsChart)).toBeNull();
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
      expect(limitCalls(calls)).toBe(1);

      await act(async () => {
        vi.advanceTimersByTime(60_000);
      });
      expect(limitCalls(calls)).toBe(2);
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
      expect(limitCalls(calls)).toBe(3);
      await screen.findByText(formatShare(0.5));
      expect(screen.queryByRole("alert")).toBeNull();

      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(limitCalls(calls)).toBe(4);

      view.unmount();
      await act(async () => {
        vi.advanceTimersByTime(180_000);
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(limitCalls(calls)).toBe(4);
    } finally {
      vi.useRealTimers();
    }
  });
});
