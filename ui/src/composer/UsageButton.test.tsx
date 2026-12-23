import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type {
  AgentCatalog,
  SessionUsage,
  UsageModel,
  UsageTotals,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { UsageButton } from "./UsageButton";
import { useTurnEnded, type UsageTurn } from "./usagePopup";

// Owned is the button as the composer holds it: the turn's ends counted
// there.
function Owned(props: Omit<Parameters<typeof UsageButton>[0], "ended">) {
  return <UsageButton {...props} ended={useTurnEnded(props.turn)} />;
}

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
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  linked: [],
};
// One more turn than standard.
const later: SessionUsage = {
  ...standard,
  totals: { ...totals, turns: 4, costUsd: 20 },
};

const T1 = "2026-12-01T10:00:00Z";

// No turn has ended.
const none: SessionUsage = {
  ...standard,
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
  models: [],
};

function show(
  answer: Answer | Answer[],
  turnOpen = false,
  work?: UsageTurn["work"],
) {
  const calls = routeFetch({ [USAGE]: answer });
  const ui = (open: boolean) => (
    <Owned
      sessionId="s1"
      turn={{
        open,
        startedAt: open ? T1 : undefined,
        work: open ? work : undefined,
      }}
      catalog={catalog}
    />
  );
  const view = render(ui(turnOpen));
  return {
    calls,
    setTurn: (open: boolean) => view.rerender(ui(open)),
  };
}

const button = () => screen.getByRole("button", { name: en.usageOpen });

function open(): HTMLElement {
  fireEvent.click(button());
  return screen.getByRole("dialog", { name: en.usageTitle });
}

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
    // Not in the catalog: a release named by its id.
    expect(rows[1]).toHaveTextContent("Haiku 5.5");
    expect(rows[1]).toHaveTextContent("1 of 3 turns");
    expect(
      screen.getByText(en.usageUnattributed).closest("div"),
    ).toHaveTextContent("$0.50");
    expect(screen.queryByText(en.usageSessions)).toBeNull();
    expect(screen.queryByText(en.usageNotInTotal)).toBeNull();
  });

  it("names each session's agent after its model, with no agent pill", async () => {
    show(
      json(200, {
        ...standard,
        started: [
          {
            sessionId: "s2",
            title: "Build it",
            provider: "claude",
            model: "claude-fable-5-2",
            worksIn: "s1",
            archived: false,
            totals,
            models: [],
          },
        ],
      } satisfies SessionUsage),
    );
    const dialog = open();
    await screen.findByText(en.usageSessions);
    const rows = dialog.querySelectorAll(".usage-xrow");
    expect(rows).toHaveLength(2);
    const note = (row: Element) => row.querySelector(".d")?.textContent;
    expect(note(rows[0])).toBe(
      [resources.en.common.agentClaude, "3 turns"].join(en.usageSep),
    );
    expect(note(rows[1])).toBe(
      [
        en.usageRoleImplementer,
        "Fable 5.2",
        resources.en.common.agentClaude,
        "3 turns",
      ].join(en.usageSep),
    );
    expect(dialog.querySelector(".prov")).toBeNull();
  });

  it("counts the spec and build group, its members before the sessions started", async () => {
    const other = (sessionId: string, costUsd: number) => ({
      sessionId,
      title: sessionId,
      provider: "claude",
      archived: false,
      totals: { ...totals, costUsd },
      models: [],
    });
    show(
      json(200, {
        ...standard,
        started: [other("Reviewer", 0.5)],
        linked: [
          { ...other("The spec", 2), link: "spec" },
          other("Spec reviewer", 1),
        ],
      } satisfies SessionUsage),
    );
    const dialog = open();
    expect(await screen.findByText("$16.00")).toBeInTheDocument();
    expect(screen.getByText(/tokens with spec and build$/)).toBeInTheDocument();
    const rows = [...dialog.querySelectorAll(".usage-xrow .t")];
    expect(rows.map((r) => r.textContent)).toEqual([
      en.usageThisSession,
      "The spec",
      "Reviewer",
      "Spec reviewer",
    ]);
    expect(
      dialog.querySelectorAll(".usage-xrow")[1].querySelector(".d"),
    ).toHaveTextContent(new RegExp(`^${en.usageRoleSpec}`));
  });

  it("reads again when the turn ends, the old figures staying", async () => {
    const { calls, setTurn } = show(
      [json(200, standard), json(200, later)],
      true,
      { tools: 3 },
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

  describe("while a turn runs", () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["Date"] });
      // An hour into the open turn.
      vi.setSystemTime(Date.parse(T1) + 3_600_000);
    });
    afterEach(() => {
      vi.useRealTimers();
    });

    it("adds its time so far to the ended turns' time", async () => {
      // The ledger has the turn only on the second read after its end.
      const ledgered: SessionUsage = {
        ...standard,
        totals: { ...totals, turns: 4, durationMs: 134_000 + 4_200_000 },
      };
      const { calls, setTurn } = show(
        [json(200, standard), json(200, standard), json(200, ledgered)],
        true,
        { tools: 3 },
      );
      const dialog = open();
      expect(
        await within(dialog).findByText("1h 02m working"),
      ).toBeInTheDocument();
      setTurn(false);
      await waitFor(() => expect(calls).toHaveLength(2));
      // Still counted while the ledger lacks it.
      expect(within(dialog).getByText("1h 02m working")).toBeInTheDocument();
      expect(
        await within(dialog).findByText("1h 12m working"),
      ).toBeInTheDocument();
    });

    it("leaves it out while the host is gone", async () => {
      show(json(200, standard), true);
      const dialog = open();
      expect(
        await within(dialog).findByText("2m 14s working"),
      ).toBeInTheDocument();
    });
  });

  it("shows the running turn's work while no turn has ended", async () => {
    show(json(200, none), true, { tools: 268, tokens: 104_112 });
    const dialog = open();
    expect(
      await within(dialog).findByText(en.usageRunningTitle),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("268 tool calls")).toBeInTheDocument();
    expect(
      within(dialog).getByText("≥ 104.1K tokens in subagents"),
    ).toBeInTheDocument();
    expect(within(dialog).getByText(en.usageRunningTurn)).toBeInTheDocument();
    expect(within(dialog).queryByText(en.usageEmpty)).toBeNull();
  });

  it("marks what a running turn cost so far as an estimate, the first turn's too", async () => {
    const so = (costUsd: number) => ({
      own: [],
      subagents: [],
      models: [{ provider: "claude", model: opus.model, costUsd }],
      costUsd,
    });
    const work = { tools: 1 };
    show(json(200, { ...none, open: so(0.4) }), true, work);
    const dialog = open();
    const hero = () => dialog.querySelector(".usage-hero-n");
    await waitFor(() => expect(hero()).toHaveTextContent(/^≈\$0\.40$/));
    expect(screen.getByText(en.usageRunningEstimate)).toBeInTheDocument();
    expect(screen.queryByText(en.usageRunningTurn)).toBeNull();
    cleanup();

    // Its model has no list rate.
    const { costUsd: _, ...unpriced } = so(0);
    show(json(200, { ...standard, open: unpriced }), true, work);
    open();
    await screen.findByText("$12.50");
    expect(screen.getByText(en.usageRunningTurn)).toBeInTheDocument();
    expect(screen.queryByText(en.usageRunningEstimate)).toBeNull();
    cleanup();

    const child = {
      sessionId: "s2",
      provider: "claude",
      archived: false,
      totals: none.totals,
      models: [],
      open: so(0.3),
    };
    const beside = { ...standard, open: so(0.5), started: [child] };
    show(json(200, beside), true, work);
    open();
    await screen.findByText("≈$13.30");
    // Opus 11 ended, 0.5 and 0.3 running; Haiku as reported.
    const rows = document.querySelectorAll("button.usage-mrow .c");
    expect([...rows].map((r) => r.textContent)).toEqual(["≈$11.80", "$1.00"]);
    const sessions = document.querySelectorAll(".usage-xrow .c");
    expect([...sessions].map((r) => r.textContent)).toEqual([
      "≈$13.00",
      "≈$0.30",
    ]);
  });

  it("leaves the tokens out when no subagent reported any", async () => {
    show(json(200, none), true, { tools: 1 });
    const dialog = open();
    expect(await within(dialog).findByText("1 tool call")).toBeInTheDocument();
    expect(within(dialog).queryByText(/tokens in subagents/)).toBeNull();
  });

  it("shows no running turn while the host is gone", async () => {
    // The log's turn is open, its work left out: the host is down.
    show(json(200, none), true);
    const dialog = open();
    expect(await within(dialog).findByText(en.usageEmpty)).toBeInTheDocument();
    expect(within(dialog).queryByText(en.usageRunningTitle)).toBeNull();
  });

  it("says no turn has ended while none runs", async () => {
    show(json(200, none));
    const dialog = open();
    expect(await within(dialog).findByText(en.usageEmpty)).toBeInTheDocument();
    expect(within(dialog).queryByText(en.usageRunningTitle)).toBeNull();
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
  });
});
