import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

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
// One more turn than standard.
const six = usageOf(Array.from({ length: 6 }, () => of100K(500)));
const standardCompaction: Compaction = {
  seq: 45,
  ts: "2025-12-01T10:04:30Z",
  trigger: "auto",
  preTokens: 96_000,
  postTokens: 20_500,
};

// inTurn is a compaction that ran in usageOf's turn n.
const inTurn = (n: number): Compaction => ({
  seq: n * 10 - 5,
  ts: new Date(Date.UTC(2025, 11, 1, 10, n - 1, 30)).toISOString(),
});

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
    provider = "claude",
    compactions = [],
    compacted,
    turnOpen = false,
  }: {
    used?: number;
    provider?: string;
    compactions?: Compaction[];
    compacted?: Compaction;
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
      provider={provider}
      compactions={compactions}
      compacted={compacted}
    />
  );
  const view = render(ui(turnOpen));
  return {
    calls,
    setTurn: (open: boolean) => view.rerender(ui(open)),
    setSession: (id: string) => view.rerender(ui(turnOpen, id)),
    setContext: (context: ContextUsage) =>
      view.rerender(ui(turnOpen, "s1", context)),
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

  it("reads nothing while closed and shows no text", () => {
    const { calls } = show(json(200, standard), { turnOpen: true });
    expect(ring()).toHaveTextContent("");
    expect(ring()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(calls).toHaveLength(0);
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

  it.each([
    ["warn", 81_000, "81K", en.contextSentenceWarn],
    ["full", 94_000, "94K", en.contextSentenceFull],
  ])("says what a %s window means", async (tone, used, text, want) => {
    show(json(200, standard), { used });
    open();
    expect(screen.getByText(sentence(want, text))).toBeInTheDocument();
    expect(ring()).toHaveAttribute("data-tone", tone);
    await chart();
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

  it("names no share when the last turn reported no context", async () => {
    show(json(200, usageOf([of100K(500), undefined])));
    open();
    expect(await chart()).toHaveAccessibleName("Context at the end of 2 turns");
  });

  it("shows no share of a turn without a limit", async () => {
    show(json(200, usageOf([of100K(500), { tokens: 90_000 }])));
    open();
    const el = await chart();
    expect(el).toHaveAccessibleName("Context at the end of 2 turns");
    const col = colsOf(el)[1];
    expect(col).toHaveAttribute("class", "ctx-col");
    expect(col).toBeEmptyDOMElement();
    hover(el, 1);
    expect(screen.getByRole("status")).toHaveTextContent(/Context90K$/);
  });

  it.each([
    ["only these", 60],
    ["all, from an older server", 150],
  ])("draws the last turns of a long session: %s", async (_, listed) => {
    const long = usageOf(
      Array.from({ length: 150 }, (_, i) => of100K(100 * (i + 1))),
    );
    show(json(200, { ...long, turns: long.turns!.slice(-listed) }), {
      // In turn 2, not drawn; in turn 150.
      compactions: [inTurn(2), inTurn(150)],
    });
    open();
    const el = await chart();
    const cols = colsOf(el);
    expect(cols).toHaveLength(60);
    expect(cols.filter((c) => c.classList.contains("cmp"))).toEqual([cols[59]]);
    expect(screen.getByText("150 turns")).toBeInTheDocument();
    expect(
      screen.getByText("Context at the end of the last 60 turns"),
    ).toBeInTheDocument();
    hover(el, 59);
    expect(screen.getByRole("status")).toHaveTextContent(/^Turn 150 /);
    hover(el, 0);
    expect(screen.getByRole("status")).toHaveTextContent(/^Turn 91 /);
  });

  it("shows no mark for a compaction before the drawn turns", async () => {
    const long = usageOf(Array.from({ length: 61 }, () => of100K(500)));
    show(json(200, long), { compactions: [inTurn(1)] });
    open();
    expect((await chart()).querySelector(".cmp")).toBeNull();
    expect(screen.queryByText(en.contextCompactedMark)).toBeNull();
  });

  it("caps a column at the limit", async () => {
    show(json(200, usageOf([{ tokens: 300, limit: 200 }])));
    open();
    const [col] = colsOf(await chart());
    expect(col.querySelector("i")?.style.height).toBe("100%");
    expect(col).toHaveClass("full");
  });

  it("marks the turn a compaction ran in", async () => {
    show(json(200, standard), {
      compactions: [
        inTurn(2),
        standardCompaction,
        // Newer than every ended turn.
        inTurn(6),
      ],
    });
    open();
    const cols = colsOf(await chart());
    expect(cols.map((c) => c.classList.contains("cmp"))).toEqual([
      false,
      true,
      false,
      false,
      true,
    ]);
    expect(screen.getByText(en.contextCompactedMark)).toBeInTheDocument();
    expect(screen.getByText("3 compactions")).toBeInTheDocument();
  });

  it.each([
    ["after every ended turn", inTurn(6)],
    ["before its next turn's start", { seq: 25, ts: "2025-12-01T10:01:59Z" }],
  ])("shows no mark of a compaction %s", async (_, compaction) => {
    show(json(200, standard), { compactions: [compaction] });
    open();
    expect((await chart()).querySelector(".cmp")).toBeNull();
    expect(screen.getByText("1 compaction")).toBeInTheDocument();
    expect(screen.queryByText(en.contextCompactedMark)).toBeNull();
  });

  it("says what the conversation was compacted from", async () => {
    show(json(200, standard), {
      used: 20_500,
      compactions: [standardCompaction],
      compacted: standardCompaction,
    });
    open();
    expect(
      screen.getByText(sentence(en.contextSentenceCompacted, "20.5K", "96K")),
    ).toBeInTheDocument();
    await chart();
  });

  it("takes no equal figure for a compaction's", async () => {
    show(json(200, standard), {
      used: 20_500,
      compactions: [standardCompaction],
    });
    open();
    expect(
      screen.getByText(sentence(en.contextSentenceCalm, "20.5K")),
    ).toBeInTheDocument();
    await chart();
  });

  it("knows no compactions of OpenCode", async () => {
    show(json(200, standard), {
      provider: "opencode",
      compactions: [standardCompaction],
      compacted: standardCompaction,
    });
    const dialog = open();
    expect(
      screen.getByText(sentence(en.contextSentenceOpenCode, "38K")),
    ).toBeInTheDocument();
    expect(dialog.querySelector(".usage-facts")).toBeNull();
    const el = await chart();
    expect(screen.getByText("5 turns")).toBeInTheDocument();
    expect(screen.queryByText(/\d compaction|No compactions/)).toBeNull();
    expect(el.querySelector(".cmp")).toBeNull();
    expect(screen.getByText(en.contextOpenCodeDrops)).toBeInTheDocument();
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

  it("shows the tip below the chart where the popover cuts it off above", async () => {
    show(json(200, standard));
    open();
    const el = await chart();
    // The chart at the popover's top edge (scrolled), room below.
    const rects = new Map<string, DOMRect>([
      ["ctx-chart", new DOMRect(0, 100, 200, 56)],
      ["usage-pop", new DOMRect(0, 90, 200, 300)],
    ]);
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
      function (this: Element) {
        for (const [cls, r] of rects)
          if (this.classList.contains(cls)) return r;
        if (!this.classList.contains("ctx-col")) return new DOMRect();
        const i = [...this.parentElement!.children].indexOf(this);
        return new DOMRect(i * 10, 0, 8, 100);
      },
    );
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(60);
    vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(
      function (this: Element) {
        return rects.get("usage-pop")!.height;
      },
    );
    hover(el, 1);
    const tip = screen.getByRole("status").querySelector(".ctx-tip")!;
    expect(tip).toHaveClass("below");
    // Room above again: the tip goes back over the chart.
    rects.set("usage-pop", new DOMRect(0, 0, 200, 300));
    hover(el, 2);
    expect(tip).not.toHaveClass("below");
    // Scrolled under a pointer that stays on the column: no render, the
    // scroll places it.
    const pop = screen.getByRole("dialog");
    rects.set("usage-pop", new DOMRect(0, 90, 200, 300));
    fireEvent.scroll(pop);
    expect(tip).toHaveClass("below");
    // Cut off on both sides: above, the popover's scroll stays as it is.
    rects.set("usage-pop", new DOMRect(0, 90, 200, 100));
    fireEvent.scroll(pop);
    expect(tip).not.toHaveClass("below");
  });

  it("keeps the tip over the gap between two columns", async () => {
    show(json(200, standard));
    open();
    const el = await chart();
    const cols = colsOf(el);
    const tip = screen.getByRole("status");
    hover(cols[1], 1, 7.5);
    expect(tip).toHaveTextContent(/^Turn 2 /);
    fireEvent.mouseLeave(cols[1], { relatedTarget: el });
    expect(tip).toHaveTextContent(/^Turn 2 /);
    hover(el, 1, 8.5);
    expect(tip).toHaveTextContent(/^Turn 2 /);
    hover(el, 1, 9.5);
    expect(tip).toHaveTextContent(/^Turn 3 /);
    fireEvent.mouseEnter(cols[2], { relatedTarget: el });
    expect(tip).toHaveTextContent(/^Turn 3 /);
    hover(cols[2], 2);
    expect(tip).toHaveTextContent(/^Turn 3 /);
  });

  it("shows a turn's own limit in its tip", async () => {
    show(json(200, usageOf([{ tokens: 50_000, limit: 200_000 }])));
    open();
    hover(await chart(), 0);
    expect(screen.getByRole("status")).toHaveTextContent(
      "Context50K of 200KShare25%",
    );
  });

  it("dates a turn that did not end today", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2025-12-02T11:00:00Z"));
    const usage = usageOf([of100K(500), of100K(600)]);
    usage.turns![1].endedAt = "2025-12-02T10:30:00Z";
    show(json(200, usage));
    open();
    const el = await chart();
    const head = () =>
      screen.getByRole("status").querySelector("b")?.textContent;
    hover(el, 0);
    expect(head()).toBe(`Turn 1${EN}·${EN}01.12.2025, 11:01`);
    hover(el, 1);
    expect(head()).toBe(`Turn 2${EN}·${EN}11:30`);
  });

  it("shows the columns' figures by keyboard", async () => {
    show(json(200, standard));
    open();
    const el = await chart();
    const cols = colsOf(el);
    const tip = screen.getByRole("status");
    // press expects the key to be taken and turn n's figures to show.
    const press = (key: string, n: number) => {
      expect(fireEvent.keyDown(el, { key })).toBe(false);
      expect(tip).toHaveTextContent(new RegExp(`^Turn ${n} `));
      expect(cols.filter((c) => c.classList.contains("on"))).toEqual([
        cols[n - 1],
      ]);
    };
    expect(el).toHaveAttribute("tabindex", "0");
    act(() => el.focus());
    expect(tip).toBeEmptyDOMElement();
    press("ArrowLeft", 5);
    press("ArrowLeft", 4);
    press("ArrowRight", 5);
    press("ArrowRight", 5);
    press("Home", 1);
    press("ArrowLeft", 1);
    press("End", 5);
    act(() => el.blur());
    expect(tip).toBeEmptyDOMElement();
    act(() => el.focus());
    press("ArrowRight", 1);
    // The mouse's column is the keys' too.
    hover(el, 2);
    press("ArrowRight", 4);
    fireEvent.keyDown(el, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(ring()).toHaveFocus();
  });

  it("leaves a compaction without both figures out of the tip", async () => {
    show(json(200, standard), {
      compactions: [{ ...inTurn(5), preTokens: 96_000 }],
    });
    open();
    const el = await chart();
    expect(colsOf(el)[4]).toHaveClass("cmp");
    hover(el, 4);
    const tip = screen.getByRole("status");
    expect(tip).toHaveTextContent(/^Turn 5 /);
    expect(tip).not.toHaveTextContent("Compacted");
  });

  it.each([
    ["no context", undefined],
    ["no limit", { tokens: 500 }],
  ])("says that the turns reported no context: %s", async (_, context) => {
    show(json(200, usageOf([undefined, context])));
    open();
    expect(await screen.findByText(en.contextNoContext)).toBeInTheDocument();
    expect(screen.getByText("2 turns")).toBeInTheDocument();
    expect(screen.queryByText(en.contextNoTurns)).toBeNull();
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("says that no turn has ended yet", async () => {
    show(json(200, usageOf([])));
    open();
    expect(await screen.findByText(en.contextNoTurns)).toBeInTheDocument();
    expect(screen.queryByRole("img")).toBeNull();
  });

  it("keeps the fill when the read fails", async () => {
    show(json(500, { code: "internal" }));
    open();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.internal,
    );
    expect(screen.getByText("38%")).toBeInTheDocument();
  });

  it("reads again when the turn ends", async () => {
    const { calls, setTurn } = show([json(200, standard), json(200, six)], {
      turnOpen: true,
    });
    open();
    expect(await screen.findByText("5 turns")).toBeInTheDocument();
    setTurn(false);
    expect(await screen.findByText("6 turns")).toBeInTheDocument();
    // Once more: the server may have lacked some of the turn.
    await waitFor(() => expect(calls.length).toBeGreaterThanOrEqual(3));
    expect(calls).toHaveLength(3);
    expect(screen.queryByText(en.usageStale)).toBeNull();
  });

  it("says when the reads after a turn's end fail, until one succeeds", async () => {
    const { calls, setTurn } = show(
      [
        json(200, standard),
        ...Array.from({ length: 4 }, () => json(500, { code: "internal" })),
        json(200, six),
      ],
      { turnOpen: true },
    );
    open();
    expect(await screen.findByText("5 turns")).toBeInTheDocument();
    setTurn(false);
    await waitFor(() => expect(calls.length).toBeGreaterThanOrEqual(5));
    expect(await screen.findByText(en.usageStale)).toBeInTheDocument();
    expect(calls).toHaveLength(5);
    setTurn(true);
    setTurn(false);
    expect(await screen.findByText("6 turns")).toBeInTheDocument();
    expect(screen.queryByText(en.usageStale)).toBeNull();
  });

  it.each([
    [{ tokens: 0 }, en.contextSentenceNoLimit],
    [{ tokens: 38_000 }, sentence(en.contextSentenceNoLimitUsed, "38K")],
  ])("stays open without a limit: %o", async (context, want) => {
    const { calls, setContext } = show(json(200, standard));
    const dialog = open();
    await chart();
    setContext(context);
    expect(screen.getByRole("dialog")).toBe(dialog);
    expect(dialog).toHaveFocus();
    expect(screen.getByText(want)).toBeInTheDocument();
    expect(screen.getByText(en.usageNone)).toHaveClass("usage-hero-n", "none");
    expect(colsOf(await chart())).toHaveLength(5);
    const bare = screen.getByRole("button", { name: en.contextLabel });
    expect(bare).toHaveAttribute("data-tone", "calm");
    expect(bare.querySelector(".ctx-ring-fill")).toBeNull();
    expect(calls).toHaveLength(1);
    fireEvent.click(bare);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("shows nothing without a limit while closed", () => {
    const { setContext } = show(json(200, standard));
    setContext({ tokens: 38_000 });
    expect(screen.queryByRole("button")).toBeNull();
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

  it("closes on Escape and focuses the ring", async () => {
    show(json(200, standard));
    const dialog = open();
    expect(dialog).toHaveFocus();
    await chart();
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(ring()).toHaveFocus();
  });
});
