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
  SessionRole,
  SessionUsage,
  UsageModel,
  UsageTotals,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { UsageButton } from "./UsageButton";

const en = resources.en.composer;
const USAGE = "GET /api/sessions/s1/usage";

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
        { id: "claude-opus-5-5", label: "Opus 5.5" },
        { id: "claude-fable-5-2", label: "Fable 5.2" },
      ],
    },
  ],
  modes: ["auto"],
};

const totals: UsageTotals = {
  turns: 3,
  unreportedTurns: 0,
  durationMs: 134_000,
  usage: {
    inputTokens: 1000,
    outputTokens: 2000,
    cacheReadTokens: 90_000,
    cacheWriteTokens: 7000,
  },
  costUsd: 12.5,
};
const opus: UsageModel = {
  provider: "claude",
  model: "claude-opus-5-5",
  turns: 3,
  usage: {
    inputTokens: 900,
    outputTokens: 1800,
    cacheReadTokens: 81_000,
    cacheWriteTokens: 6000,
  },
  costUsd: 11,
};
const haiku: UsageModel = {
  provider: "claude",
  model: "claude-haiku-5-5",
  turns: 1,
  usage: {
    inputTokens: 100,
    outputTokens: 200,
    cacheReadTokens: 9000,
    cacheWriteTokens: 1000,
  },
  costUsd: 1,
};
const standard: SessionUsage = {
  sessionId: "s1",
  provider: "claude",
  totals,
  models: [opus, haiku],
  subagents: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
};
// One more turn than standard.
const later: SessionUsage = {
  ...standard,
  totals: { ...totals, turns: 4, costUsd: 20 },
};
const mixed: SessionUsage = {
  ...standard,
  composition: "orchestrated-opencode",
  helpers: {
    calls: 9,
    inputTokens: 14_200,
    outputTokens: 1100,
    costUsd: 0.013,
  },
  started: [
    {
      sessionId: "s2",
      title: "Write the fix",
      provider: "opencode",
      model: "deepseek/flash",
      worksIn: "s1",
      archived: false,
      totals: {
        ...totals,
        turns: 2,
        costUsd: 0.75,
        unreportedTurns: 1,
      },
      models: [],
    },
    {
      sessionId: "s3",
      provider: "claude",
      archived: false,
      totals: {
        ...totals,
        turns: 1,
        costUsd: undefined,
      },
      models: [],
    },
  ],
};

const T1 = "2026-12-01T10:00:00Z";
const T2 = "2026-12-01T10:05:00Z";

// An orchestrator whose composition saved against one model.
const fable = {
  model: "claude-fable-5-2",
  costUsd: 44,
  comparedCostUsd: 26.4,
  skippedTurns: 0,
};
const savedUsage: SessionUsage = {
  ...standard,
  composition: "orchestrated-claude",
  baseline: fable,
  totals: { ...totals, costUsd: 26.4 },
};

function show(answer: Answer | Answer[], turnOpen = false, role?: SessionRole) {
  const calls = routeFetch({ [USAGE]: answer });
  const ui = (open: boolean, startedAt: string | undefined) => (
    <UsageButton
      sessionId="s1"
      turn={{ open, startedAt }}
      role={role}
      catalog={catalog}
    />
  );
  const first = (open: boolean) => (open ? T1 : undefined);
  const view = render(ui(turnOpen, first(turnOpen)));
  return {
    calls,
    setTurn: (open: boolean, startedAt = first(open)) =>
      view.rerender(ui(open, startedAt)),
    // The log does not tell the open turn's start.
    hideStart: () => view.rerender(ui(true, undefined)),
  };
}

const button = () => screen.getByRole("button", { name: en.usageOpen });

function open(): HTMLElement {
  fireEvent.click(button());
  return screen.getByRole("dialog", { name: en.usageTitle });
}

// legend is a token kind's row in the legend.
const legend = (name: string) => screen.getByText(name).parentElement;

describe("UsageButton", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("reads nothing while closed and shows no text", () => {
    const { calls } = show(json(200, standard), true);
    expect(button()).toHaveTextContent("");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(calls).toHaveLength(0);
  });

  it("shows the cost and the models on opening", async () => {
    const { calls } = show(json(200, standard));
    const dialog = open();
    expect(screen.getByText(en.usageLoading)).toBeInTheDocument();
    expect(await screen.findByText("$12.50")).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    expect(button()).toHaveTextContent("");
    expect(screen.getByText("2m 14s working")).toBeInTheDocument();
    const rows = dialog.querySelectorAll("button.usage-mrow");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("Opus 5.5");
    expect(rows[0]).toHaveTextContent("$11.00");
    // Not in the catalog: its id.
    expect(rows[1]).toHaveTextContent("claude-haiku-5-5");
    expect(rows[1]).toHaveTextContent("1 of 3 turns");
    expect(
      screen.getByText(en.usageUnattributed).closest("div"),
    ).toHaveTextContent("$0.50");
    expect(screen.queryByText(en.usageSessions)).toBeNull();
    expect(screen.queryByText(en.usageNotInTotal)).toBeNull();
  });

  it("lists the sessions", async () => {
    show(json(200, mixed));
    const dialog = open();
    expect(await screen.findByText("$13.25")).toBeInTheDocument();
    expect(dialog.querySelector(".usage-split")).toBeNull();
    const row = (text: string) =>
      screen.getByText(text).closest<HTMLElement>(".usage-xrow")!;
    expect(row("Write the fix")).toHaveTextContent(en.usageRoleImplementer);
    expect(row("Write the fix")).toHaveTextContent("2 turns");
    expect(row("Write the fix")).toHaveTextContent("≥ $0.75");
    expect(row(en.usageUntitled)).toHaveTextContent(en.usageRoleStarted);
    expect(row(en.usageUntitled)).toHaveTextContent("–");
    expect(row(en.usageHelperCalls)).toHaveTextContent(
      "9 calls · 15.3K tokens",
    );
    expect(row(en.usageHelperCalls)).toHaveTextContent("$0.01");
  });

  it("tells the review sessions from the implementer's", async () => {
    const worker = mixed.started[0];
    show(
      json(200, {
        ...mixed,
        started: [
          worker,
          {
            ...worker,
            sessionId: "s4",
            title: "Challenge it",
            reviewRole: "plan-reviewer",
          },
          {
            ...worker,
            sessionId: "s5",
            title: "Check it",
            reviewRole: "reviewer",
          },
        ],
      } satisfies SessionUsage),
    );
    open();
    const label = (title: string) =>
      screen
        .getByText(title)
        .closest(".usage-xrow")
        ?.querySelector(".d")
        ?.textContent?.split(en.usageSep)[0];
    await waitFor(() =>
      expect(label("Write the fix")).toBe(en.usageRoleImplementer),
    );
    expect(label("Challenge it")).toBe(en.usageRolePlanReviewer);
    expect(label("Check it")).toBe(en.usageRoleReviewer);
  });

  it("shows the total plainly with an unreported turn", async () => {
    show(json(200, { ...standard, totals: { ...totals, unreportedTurns: 1 } }));
    open();
    await screen.findByText("$12.50");
    expect(
      screen.getByText(en.usageUnreported_one.replace("{{n}}", "1")),
    ).toBeInTheDocument();
  });

  it("takes the started sessions into the head's hint and tokens", async () => {
    show(json(200, mixed));
    open();
    expect(await screen.findByText("$13.25")).toBeInTheDocument();
    expect(
      screen.getByText(en.usageUnreported_one.replace("{{n}}", "1")),
    ).toBeInTheDocument();
    expect(
      screen.getByText(en.usageTokensFactAll.replace("{{n}}", "300K")),
    ).toBeInTheDocument();
  });

  it("shows what the composition saved against one model", async () => {
    show(json(200, savedUsage));
    open();
    const line = await screen.findByTitle(
      en.usageSavedHint.replace("{{model}}", "Fable 5.2"),
    );
    expect(line).toHaveTextContent(
      `${en.usageSavedAmount.replace("{{amount}}", "$18")} ${en.usageSavedThan.replace("{{model}}", "Fable 5.2")}`,
    );
    expect(line).toHaveTextContent(
      en.usageSavedShare.replace("{{share}}", "40%"),
    );
    expect(line.querySelector(".skipped")).toBeNull();
  });

  it("names the turns the saving leaves out", async () => {
    show(
      json(200, {
        ...savedUsage,
        baseline: { ...fable, skippedTurns: 2 },
        totals: { ...savedUsage.totals, costUsd: 30, unreportedTurns: 2 },
      }),
    );
    open();
    const line = await screen.findByTitle(
      en.usageSavedHint.replace("{{model}}", "Fable 5.2"),
    );
    expect(line).toHaveTextContent(
      en.usageSavedAmount.replace("{{amount}}", "$18"),
    );
    expect(line).toHaveTextContent(
      en.usageSavedSkipped_other.replace("{{n}}", "2"),
    );
  });

  it("names the baseline model by its id without a catalog", async () => {
    routeFetch({ [USAGE]: json(200, savedUsage) });
    render(<UsageButton sessionId="s1" turn={{ open: false }} />);
    open();
    const line = await screen.findByTitle(
      en.usageSavedHint.replace("{{model}}", "claude-fable-5-2"),
    );
    expect(line).toHaveTextContent(
      en.usageSavedThan.replace("{{model}}", "claude-fable-5-2"),
    );
  });

  it.each([
    ["without a baseline", { ...savedUsage, baseline: undefined }],
    [
      "with a saving below one percent",
      { ...savedUsage, baseline: { ...fable, costUsd: 26.5 } },
    ],
    [
      "with a baseline below the compared cost",
      { ...savedUsage, baseline: { ...fable, costUsd: 20 } },
    ],
  ])("shows no saved line %s", async (_, usage) => {
    show(json(200, usage));
    const dialog = open();
    await screen.findByText(en.usageByModel);
    expect(dialog.querySelector(".usage-saved")).toBeNull();
  });

  it.each([
    ["orchestrator", /^Orchestrator\s·\s3 turns/],
    ["standard", /^3 turns/],
  ] as const)("notes this session's role: %s", async (role, note) => {
    show(json(200, mixed), false, role);
    open();
    const name = await screen.findByText(en.usageThisSession);
    const row = name.closest(".usage-xrow");
    expect(row?.querySelector(".d")?.textContent).toMatch(note);
  });

  it("takes a composition for the role when none is given", async () => {
    show(json(200, mixed));
    open();
    const name = await screen.findByText(en.usageThisSession);
    const row = name.closest<HTMLElement>(".usage-xrow")!;
    expect(
      within(row).getByText(resources.en.common.agentOrchestratedShort),
    ).toBeInTheDocument();
    expect(row.querySelector(".d")?.textContent).toMatch(/^Orchestrator\s/);
  });

  it("notes a model's turns, its started sessions, or both", async () => {
    show(
      json(200, {
        ...standard,
        models: [opus, haiku],
        started: ["s2", "s3"].map((sessionId) => ({
          ...mixed.started[0],
          sessionId,
          models: [
            { ...opus, turns: 5 },
            { ...opus, model: "claude-sonnet-5-5", turns: 5, costUsd: 0.25 },
          ],
        })),
      } satisfies SessionUsage),
    );
    const dialog = open();
    await screen.findByText(en.usageByModel);
    const notes = [...dialog.querySelectorAll(".usage-mrow .x")].map(
      (x) => x.textContent,
    );
    const gap = String.fromCharCode(0x2002);
    expect(notes).toEqual([
      `3 of 3 turns${gap}·${gap}2 started sessions`,
      "1 of 3 turns",
      "2 started sessions",
    ]);
  });

  it("says when no cost is reported", async () => {
    show(
      json(200, {
        ...standard,
        models: [],
        totals: {
          ...totals,
          unreportedTurns: 3,
          costUsd: undefined,
        },
      }),
    );
    open();
    expect(await screen.findByText(en.usageNotReported)).toBeInTheDocument();
    expect(screen.queryByText(/\$/)).toBeNull();
    expect(
      screen.getByText(en.usageUnreportedAll_other.replace("{{n}}", "3")),
    ).toBeInTheDocument();
  });

  it("shows one model's tokens and all of them again", async () => {
    show(json(200, standard));
    open();
    const row = await screen.findByRole("button", { name: /claude-haiku-5-5/ });
    expect(legend(en.usageKindInput)).toHaveTextContent("1K");
    expect(legend(en.usageKindCacheRead)).toHaveTextContent("90K90%");
    fireEvent.click(row);
    expect(row).toHaveAttribute("aria-pressed", "true");
    expect(legend(en.usageKindInput)).toHaveTextContent("100");
    expect(legend(en.usageKindCacheRead)).toHaveTextContent("9K87%");
    const all = screen.getByRole("button", { name: en.usageAllModels });
    all.focus();
    fireEvent.click(all);
    expect(row).toHaveAttribute("aria-pressed", "false");
    expect(legend(en.usageKindCacheRead)).toHaveTextContent("90K90%");
    // The button is gone, the focus stays in the popover.
    expect(screen.getByRole("dialog")).toHaveFocus();
    // The picked row again clears it too.
    fireEvent.click(row);
    fireEvent.click(row);
    expect(
      screen.queryByRole("button", { name: en.usageAllModels }),
    ).toBeNull();
  });

  it("reads again when the turn ends, the old figures staying", async () => {
    const { calls, setTurn } = show(
      [json(200, standard), json(200, later)],
      true,
    );
    const dialog = open();
    await screen.findByText("$12.50");
    expect(screen.getByText(en.usageRunningTurn)).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    setTurn(false);
    expect(within(dialog).queryByText(en.usageLoading)).toBeNull();
    expect(await screen.findByText("$20.00")).toBeInTheDocument();
    expect(calls).toHaveLength(2);
    expect(screen.queryByText(en.usageRunningTurn)).toBeNull();
  });

  it("reads again when the next turn runs in the last one's place", async () => {
    const { calls, setTurn } = show(
      [json(200, standard), json(200, later)],
      true,
    );
    open();
    await screen.findByText("$12.50");
    setTurn(true, T2);
    expect(await screen.findByText("$20.00")).toBeInTheDocument();
    expect(calls).toHaveLength(2);
    expect(screen.getByText(en.usageRunningTurn)).toBeInTheDocument();
  });

  describe("after a turn's end", () => {
    beforeEach(() => {
      vi.useFakeTimers();
    });
    afterEach(() => {
      vi.useRealTimers();
    });
    const pass = (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });

    // endTurn opens the popover in a turn, then ends the turn: two reads.
    async function endTurn(...answers: Answer[]) {
      const { calls, setTurn } = show(answers, true);
      open();
      await pass(0);
      expect(screen.getByText("$12.50")).toBeInTheDocument();
      setTurn(false);
      await pass(0);
      expect(calls).toHaveLength(2);
      return calls;
    }

    it("reads nothing while the same turn runs on", async () => {
      const { calls, setTurn, hideStart } = show(json(200, standard), true);
      open();
      await pass(0);
      setTurn(true);
      hideStart();
      setTurn(true);
      await pass(15_000);
      expect(calls).toHaveLength(1);
    });

    it("reads three times more without the turn, then stops", async () => {
      const calls = await endTurn(json(200, standard));
      for (const reads of [3, 4, 5]) {
        await pass(1499);
        expect(calls).toHaveLength(reads - 1);
        await pass(1);
        expect(calls).toHaveLength(reads);
      }
      await pass(15_000);
      expect(calls).toHaveLength(5);
      expect(screen.queryByText(en.usageStale)).toBeNull();
    });

    it("reads on when the second read fails with the turn in", async () => {
      const calls = await endTurn(
        json(200, standard),
        json(200, later),
        json(500, { code: "internal" }),
        json(200, later),
      );
      await pass(15_000);
      expect(calls).toHaveLength(4);
      expect(screen.queryByText(en.usageStale)).toBeNull();
    });

    it("shows what the second read brings", async () => {
      await endTurn(json(200, standard), json(200, standard), json(200, later));
      await pass(1500);
      expect(screen.getByText("$20.00")).toBeInTheDocument();
    });

    it("keeps the figures when the second read fails", async () => {
      const calls = await endTurn(
        json(200, standard),
        json(200, standard),
        json(500, { code: "internal" }),
      );
      await pass(1500);
      expect(calls).toHaveLength(3);
      expect(screen.getByText("$12.50")).toBeInTheDocument();
      expect(screen.queryByRole("alert")).toBeNull();
    });

    it("keeps the figures when the read at the end fails, and catches up", async () => {
      await endTurn(
        json(200, standard),
        json(500, { code: "internal" }),
        json(200, later),
      );
      expect(screen.getByText("$12.50")).toBeInTheDocument();
      expect(screen.queryByRole("alert")).toBeNull();
      await pass(1500);
      expect(screen.getByText("$20.00")).toBeInTheDocument();
    });

    it.each([
      ["right after the end", 1000, 2],
      ["long after it", 10_000, 1],
    ])("opened %s", async (_, wait, reads) => {
      const { calls, setTurn } = show(json(200, standard), true);
      setTurn(false);
      await pass(wait);
      open();
      await pass(0);
      expect(calls).toHaveLength(1);
      await pass(1499);
      expect(calls).toHaveLength(1);
      await pass(1);
      expect(calls).toHaveLength(reads);
      await pass(15_000);
      expect(calls).toHaveLength(reads);
    });

    it("reads once when opened with no turn's end before", async () => {
      const { calls } = show(json(200, standard));
      open();
      await pass(15_000);
      expect(calls).toHaveLength(1);
    });

    it("reads no more once closed after opening late", async () => {
      const { calls, setTurn } = show(json(200, standard), true);
      setTurn(false);
      open();
      await pass(0);
      fireEvent.click(button());
      await pass(15_000);
      expect(calls).toHaveLength(1);
    });

    it("reads once more even with the turn in: its models may lack", async () => {
      const calls = await endTurn(json(200, standard), json(200, later));
      expect(screen.getByText("$20.00")).toBeInTheDocument();
      await pass(15_000);
      expect(calls).toHaveLength(3);
    });

    it("reads no more once closed", async () => {
      const calls = await endTurn(json(200, standard));
      fireEvent.click(button());
      expect(screen.queryByRole("dialog")).toBeNull();
      await pass(15_000);
      expect(calls).toHaveLength(2);
    });
  });

  it("says when the reads after a turn's end fail", async () => {
    const { calls, setTurn } = show(
      [json(200, standard), json(500, { code: "internal" })],
      true,
    );
    open();
    expect(await screen.findByText("$12.50")).toBeInTheDocument();
    setTurn(false);
    await waitFor(() => expect(calls.length).toBeGreaterThanOrEqual(5));
    expect(await screen.findByText(en.usageStale)).toBeInTheDocument();
    expect(calls).toHaveLength(5);
    expect(screen.getByText("$12.50")).toBeInTheDocument();
  });

  it("shows an error", async () => {
    show(json(500, { code: "internal" }));
    open();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.internal,
    );
  });

  it("closes on Escape and focuses the button", async () => {
    show(json(200, standard));
    const dialog = open();
    await screen.findByText("$12.50");
    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(button()).toHaveFocus();
  });

  it("closes on Escape when the focus was outside", async () => {
    routeFetch({ [USAGE]: json(200, standard) });
    render(
      <>
        <textarea />
        <UsageButton sessionId="s1" turn={{ open: false }} />
      </>,
    );
    screen.getByRole("textbox").focus();
    const dialog = open();
    expect(dialog).toHaveFocus();
    await screen.findByText("$12.50");
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(button()).toHaveFocus();
  });

  it("says that no turn has ended yet", async () => {
    show(
      json(200, {
        ...standard,
        models: [],
        totals: {
          turns: 0,
          unreportedTurns: 0,
          durationMs: 0,
          usage: {
            inputTokens: 0,
            outputTokens: 0,
            cacheReadTokens: 0,
            cacheWriteTokens: 0,
          },
        },
      }),
      true,
    );
    open();
    expect(await screen.findByText(en.usageEmpty)).toBeInTheDocument();
    expect(screen.getByText(en.usageRunningTurn)).toBeInTheDocument();
    for (const gone of [
      en.usageApiCost,
      en.usageByModel,
      en.usageTokens,
      en.usageNotInTotal,
    ]) {
      expect(screen.queryByText(gone)).toBeNull();
    }
  });
});
