import { fireEvent, render, screen, within } from "@testing-library/react";

import type { SessionUsage, UsageContext, UsageTurn } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import type { ContextUsage } from "../contract/events.gen";
import type { Compaction } from "../timeline/fold";
import { ContextButton } from "./ContextButton";
import { useTurnEnded, type UsageTurn as OpenTurn } from "./usagePopup";

const en = resources.en.composer;
const USAGE = "GET /api/sessions/s1/usage";
const EN = String.fromCharCode(0x2002);

const tokens = {
  inputTokens: 1,
  outputTokens: 1,
  cacheReadTokens: 1,
  cacheWriteTokens: 1,
};

// A turn's turn.ended has seq 10, 20, 30, ...
function usageOf(contexts: (UsageContext | undefined)[]): SessionUsage {
  const turns = contexts.map((context, i): UsageTurn => ({
    seq: (i + 1) * 10,
    turn: `t${i + 1}`,
    startedAt: new Date(Date.UTC(2025, 11, 1, 10, i)).toISOString(),
    endedAt: new Date(Date.UTC(2025, 11, 1, 10, i + 1)).toISOString(),
    durationMs: 60_000,
    outcome: "completed",
    provider: "claude",
    model: "claude-opus-5-5",
    effort: "high",
    usage: tokens,
    context,
    models: [],
    subagents: [],
  }));
  return {
    sessionId: "s1",
    provider: "claude",
    totals: {
      turns: turns.length,
      unreportedTurns: 0,
      durationMs: 60_000,
      usage: tokens,
    },
    models: [],
    subagents: [],
    linked: [],
    helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
    started: [],
    turns,
  };
}

// of100K is a context measured against the meter's limit.
const of100K = (used: number): UsageContext => ({
  tokens: used,
  limit: 100_000,
});

// Calm, warn, full, none reported, calm.
const standard = usageOf([
  of100K(40_000),
  of100K(75_000),
  of100K(90_000),
  undefined,
  of100K(1000),
]);
const standardCompaction: Compaction = {
  seq: 45,
  ts: "2025-12-01T10:04:30Z",
  trigger: "auto",
  preTokens: 96_000,
  postTokens: 20_500,
};

// Owned sees the turns end, as the composer does.
function Owned({
  turn,
  ...props
}: Omit<Parameters<typeof ContextButton>[0], "ended"> & { turn: OpenTurn }) {
  return <ContextButton {...props} ended={useTurnEnded(turn)} />;
}

function show(
  answer: Answer | Answer[],
  {
    used = 38_000,
    compactions = [],
    turnOpen = false,
  }: {
    used?: number;
    compactions?: Compaction[];
    turnOpen?: boolean;
  } = {},
) {
  const calls = routeFetch({
    [USAGE]: answer,
    "GET /api/sessions/s2/usage": json(500, { code: "internal" }),
  });
  const ui = (
    open: boolean,
    sessionId = "s1",
    context: ContextUsage | undefined = of100K(used),
  ) => (
    <Owned
      sessionId={sessionId}
      context={context}
      turn={{ open, startedAt: open ? "2025-12-01T10:00:00Z" : undefined }}
      provider="claude"
      compactions={compactions}
    />
  );
  const view = render(ui(turnOpen));
  return {
    calls,
    setSession: (id: string) => view.rerender(ui(turnOpen, id)),
  };
}

const ring = () => screen.getByRole("button", { name: /^Context window: / });

function open(): HTMLElement {
  fireEvent.click(ring());
  return screen.getByRole("dialog", { name: en.contextLabel });
}

const chart = () => screen.findByRole("img", { name: /^Context at the end/ });
const colsOf = (el: HTMLElement) => [
  ...el.querySelectorAll<HTMLElement>(".ctx-col"),
];

// A column is 8 px wide, the gap to the next 2 px.
const hover = (el: HTMLElement, i: number, x = 4) =>
  fireEvent.mouseMove(el, { clientX: i * 10 + x });

const sentence = (text: string, used: string, before = "") =>
  text
    .replace("{{used}}", used)
    .replace(/{{limit}}/g, "100K")
    .replace("{{before}}", before);

describe("ContextButton", () => {
  beforeEach(() => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
      function (this: Element) {
        if (!this.classList.contains("ctx-col")) return new DOMRect();
        const i = [...this.parentElement!.children].indexOf(this);
        return new DOMRect(i * 10, 0, 8, 100);
      },
    );
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("shows the fill at once, the turns once read", async () => {
    const { calls } = show(json(200, standard));
    const dialog = open();
    expect(within(dialog).getByText("38%")).toHaveAttribute(
      "data-tone",
      "calm",
    );
    expect(
      screen.getByText(sentence(en.contextSentenceCalm, "38K")),
    ).toBeInTheDocument();
    expect(screen.getByText(en.contextNoCompactions)).toBeInTheDocument();
    expect(screen.getByText(en.contextLoading)).toBeInTheDocument();
    expect(screen.queryByText("5 turns")).toBeNull();
    expect(await screen.findByText("5 turns")).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toMatch(/\/usage\?turns=true&tail=60$/);
  });

  it("draws a column per ended turn", async () => {
    show(json(200, standard));
    open();
    const el = await chart();
    expect(el).toHaveAccessibleName(
      "Context at the end of 5 turns, 1% at the last",
    );
    const cols = colsOf(el);
    expect(cols.map((c) => c.className)).toEqual([
      "ctx-col",
      "ctx-col warn",
      "ctx-col full",
      "ctx-col",
      "ctx-col",
    ]);
    expect(cols.map((c) => c.querySelector("i")?.style.height)).toEqual([
      "40%",
      "75%",
      "90%",
      undefined,
      "3%",
    ]);
    expect(screen.getByText(en.contextChartTop)).toBeInTheDocument();
    expect(screen.getByText(en.contextChartCaption)).toBeInTheDocument();
    expect(screen.queryByText(en.contextCompactedMark)).toBeNull();
  });

  it("shows a column's figures on hover", async () => {
    show(json(200, standard), { compactions: [standardCompaction] });
    open();
    const el = await chart();
    const cols = colsOf(el);
    const tip = screen.getByRole("status");
    const day = "01.12.2025,";
    expect(tip).toBeEmptyDOMElement();
    hover(el, 2);
    expect(tip).toHaveTextContent("Context90K of 100KShare90%");
    expect(tip.querySelector("b")?.textContent).toBe(
      `Turn 3${EN}·${EN}${day} 11:03`,
    );
    expect(cols[2]).toHaveClass("on");
    fireEvent.mouseLeave(el);
    expect(tip).toBeEmptyDOMElement();
    hover(el, 4);
    expect(tip).toHaveTextContent(
      "Context1K of 100KShare1%Compacted96K → 20.5K",
    );
    // Nothing reported: no figures.
    hover(el, 3);
    expect(tip.textContent).toBe(`Turn 4${EN}·${EN}${day} 11:04`);
  });

  it("shows nothing of one session for the next", async () => {
    const { setSession } = show(json(200, standard));
    open();
    hover(await chart(), 0);
    setSession("s2");
    expect(screen.queryByRole("img")).toBeNull();
    expect(screen.queryByText("5 turns")).toBeNull();
    expect(await screen.findByRole("alert")).toBeInTheDocument();
  });
});
