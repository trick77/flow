import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type {
  AgentCatalog,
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

const T1 = "2026-12-01T10:00:00Z";

function show(answer: Answer | Answer[], turnOpen = false) {
  const calls = routeFetch({ [USAGE]: answer });
  const ui = (open: boolean) => (
    <UsageButton
      sessionId="s1"
      turn={{ open, startedAt: open ? T1 : undefined }}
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
    // Not in the catalog: its id.
    expect(rows[1]).toHaveTextContent("claude-haiku-5-5");
    expect(rows[1]).toHaveTextContent("1 of 3 turns");
    expect(
      screen.getByText(en.usageUnattributed).closest("div"),
    ).toHaveTextContent("$0.50");
    expect(screen.queryByText(en.usageSessions)).toBeNull();
    expect(screen.queryByText(en.usageNotInTotal)).toBeNull();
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
