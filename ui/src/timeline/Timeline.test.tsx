import type { ReactNode } from "react";

import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { fixtureEvents, fixtureLines, mk } from "../test/flowEvents";
import {
  foldEvents,
  type Folded,
  type TimelineItem,
  withPreviews,
} from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";
import { clearSessionStreamCache, useSessionStream } from "./useSessionStream";

const en = resources.en;

// A folded line's accessible name: its parts around middots. The separator's
// en spaces are not folded by name matching, and jsdom's name computation
// trims them at the start of a span.
const line = (...parts: string[]) => new RegExp(`^${parts.join("\\s*·\\s*")}$`);

function stateOf(events: TypedEvent[], live: StreamState["live"] = []) {
  const s = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  return { ...s, live };
}

function show(folded: Folded, working = false) {
  return render(<Timeline sessionId="s1" folded={folded} working={working} />);
}

function row(key: string): HTMLElement {
  return screen.getByTestId(key);
}

describe("Timeline of a session only looked at", () => {
  const ask = (requestId: string, seq: number, kind: "command" | "secret") =>
    mk(
      "permission.requested",
      {
        requestId,
        tool: "Bash",
        kind,
        ...(kind === "command" && { command: `run ${requestId}` }),
        ...(kind === "secret" && { input: { name: "TOKEN" } }),
        mode: "auto",
        canAlwaysAllow: false,
      },
      { seq, turn: "t" },
    );
  const folded = foldEvents(
    stateOf([
      mk("session.started", {
        provider: "claude",
        model: "m",
        mode: "auto",
      } as never),
      mk("turn.started", { messageId: "m" }, { seq: 2, turn: "t" }),
      mk(
        "task.started",
        {
          taskId: "sh",
          kind: "shell",
          background: true,
          output: true,
          title: "sleep 40",
        },
        { seq: 3, turn: "t" },
      ),
      ask("decided", 4, "command"),
      mk(
        "permission.resolved",
        { requestId: "decided", decision: "allow_once" } as never,
        { seq: 5, turn: "t" },
      ),
      ask("open", 6, "command"),
      ask("key", 7, "secret"),
      mk(
        "question.asked",
        {
          requestId: "q",
          questions: [
            { id: "a", text: "Which?", multiSelect: false, options: [] },
          ],
        },
        { seq: 8, turn: "t" },
      ),
      mk(
        "plan.proposed",
        { requestId: "p", plan: "The plan" },
        { seq: 9, turn: "t" },
      ),
    ]),
  );
  const view = (readOnly: boolean) => (
    <Timeline
      sessionId="s1"
      folded={folded}
      working={false}
      turnOpen={false}
      readOnly={readOnly}
    />
  );

  it("shows no request that waits, resolved ones as ever, and no stop", () => {
    const { container, rerender } = render(view(false));
    // The group's line shows its rows on a click.
    for (const b of container.querySelectorAll<HTMLElement>(
      '.fold-btn[aria-expanded="false"]',
    )) {
      fireEvent.click(b);
    }
    const stop = () => screen.queryByRole("button", { name: "Stop sleep 40" });
    expect(stop()).toBeInTheDocument();
    expect(screen.getByText("The plan")).toBeInTheDocument();
    rerender(view(true));
    expect(stop()).toBeNull();
    expect(container.querySelector(".card")).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(container.querySelector(".resolved")).toHaveTextContent(
      "run decided",
    );
  });
});

describe("Timeline", () => {
  const demo = fixtureEvents("demo.jsonl");

  it("shows a preview card below the agent's text holding the address", () => {
    const folded = withPreviews(
      foldEvents(
        stateOf([
          mk(
            "assistant.text",
            {
              blockId: "b1",
              text: "Dev server: https://preview-0123456789ab-5173.example.com/",
            },
            { seq: 1 },
          ),
        ]),
      ),
      "0123456789ab",
    );
    const { container } = show(folded);
    const answer = container.querySelector(".answer");
    const card = container.querySelector(".pv-card");
    expect(answer?.nextElementSibling).toBe(card);
    expect(card?.textContent).toContain(
      en.timeline.previewPort.replace("{{port}}", "5173"),
    );
  });

  it("shows an open question and plan with the session's context", () => {
    const onAnswerInComposer = vi.fn();
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        mk(
          "question.asked",
          {
            requestId: "q",
            questions: [
              {
                id: "a",
                text: "Which key?",
                multiSelect: false,
                options: [{ id: "o", label: "SHA" }],
              },
            ],
          },
          { seq: 2, turn: "t" },
        ),
        mk(
          "plan.proposed",
          { requestId: "p", plan: "1. Go" },
          { seq: 3, turn: "t" },
        ),
      ]),
    );
    render(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        modes={["plan", "auto"]}
        modeCap="plan"
        onAnswerInComposer={onAnswerInComposer}
      />,
    );
    expect(row("question:q")).toHaveTextContent("Which key?");
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.answerInComposer }),
    );
    expect(onAnswerInComposer).toHaveBeenCalledWith("q");
    expect(row("plan:p")).toHaveTextContent("Go");
    // Capped at plan: the approval names no mode to continue in.
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.approvePlan }),
      );
      expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
        decision: "approved",
      });
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("renders the finished demo turn, its fold collapsed until opened", () => {
    show(foldEvents(stateOf(demo)));
    expect(screen.getByRole("log", { name: en.timeline.label })).toBeVisible();
    expect(screen.getByText(/clamp it server-side/)).toBeInTheDocument();
    const fold = screen.getByRole("button", {
      name: line("Worked for 3m 41s", "6 steps"),
    });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("tool:toolu_d1")).toBeNull();

    fireEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(row("tool:toolu_d1")).toHaveTextContent(
      "Read scener/backend/internal/httpapi/prefs.go",
    );
    expect(row("tool:toolu_d2")).toHaveTextContent(
      "Searched for --ui-sidebar-pref in scener/ui/src9 results",
    );
    expect(row("tool:toolu_d3")).toHaveTextContent("Created");
    expect(row("tool:toolu_d3")).toHaveTextContent(/\+5$/);
    expect(row("tool:toolu_d4")).toHaveTextContent("+15 −4");
    expect(row("tool:toolu_d6")).toHaveTextContent("Ran make check");

    // Todo list, resolved permission, answer table, files card.
    expect(screen.getByText(en.timeline.todos)).toBeInTheDocument();
    expect(screen.getByText("0 of 4")).toBeInTheDocument();
    expect(
      screen.getByText("Adding the sidebar_width column").closest("li"),
    ).toHaveClass("now");
    expect(document.querySelector(".resolved")).toHaveTextContent(
      "Allowed once make check",
    );
    expect(screen.getByRole("table")).toHaveTextContent("1'284 passed");
    const files = screen.getByText("3 files changed").closest(".card");
    expect(files).toHaveTextContent("+31 −7");
    expect(screen.queryByText("ui/src/chat/SidebarResizer.tsx")).toBeNull();
    // Finished when opened: the live region says nothing.
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
    expect(document.querySelector(".working")).toBeNull();
  });

  it("shows a running turn below its cards, the indicator at the bottom", () => {
    const { container } = show(foldEvents(stateOf(demo.slice(0, 21))), true);
    // The todo list and the permission card sit below the group: its line
    // reads as a group's size, the live indication is at the bottom.
    const fold = screen.getByRole("button", {
      name: line("6 steps", "1 running"),
    });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold.querySelector(".spin")).toBeNull();
    expect(screen.queryByTestId("tool:toolu_d6")).toBeNull();
    fireEvent.click(fold);
    expect(row("tool:toolu_d6")).toHaveTextContent("Running make check");
    expect(row("tool:toolu_d6").querySelector(".spin")).not.toBeNull();
    const working = container.querySelector(".working") as HTMLElement;
    expect(working).toHaveTextContent(/^Working for .* · Run the gate$/);
    expect(container.querySelector(".tl")?.lastElementChild).toBe(working);
    // An open card for the request that is not resolved yet.
    const asking = foldEvents(stateOf(demo.slice(0, 18)));
    const second = show(asking, true).container;
    expect(second.querySelector(".perm")).not.toBeNull();
    expect(second.querySelector(".working")).toHaveTextContent(
      /^Working for [^·]+$/,
    );
  });

  it("renders the kind fixtures: errors, subagents, a held call, dividers, notices", () => {
    const events = fixtureEvents("events.jsonl");
    show(foldEvents({ ...emptyStream, events }));
    // The turn's text splits it: the steps before it, then the rest with the
    // clock. The failed test run shows on the folded line.
    fireEvent.click(
      screen.getByRole("button", { name: line("4 steps", "1 failed") }),
    );
    fireEvent.click(
      screen.getByRole("button", {
        name: line("Worked for 6m 40s", "3 steps"),
      }),
    );
    expect(row("tool:toolu_03")).toHaveTextContent("2 of 20 failed");
    expect(row("tool:toolu_03").querySelector(".tsrc.bad")).not.toBeNull();
    expect(row("tool:toolu_05")).toHaveTextContent(
      "Subagent review migrations",
    );
    expect(row("tool:toolu_06")).toHaveClass("nested");
    expect(row("tool:toolu_07")).toHaveTextContent(/^Ran go test/);
    expect(screen.getByRole("separator")).toHaveTextContent(
      "Session resumed · 26.11.2026",
    );
    expect(
      screen.getByText(en.timeline.notices.context_compacted),
    ).toBeInTheDocument();
    // The report delivery folds into its card: no bubble repeats it.
    expect(screen.queryByText(en.timeline.fromChild)).toBeNull();
    expect(screen.getByText(en.timeline.childStarted)).toBeInTheDocument();
    expect(screen.getByText(en.timeline.childReported)).toBeInTheDocument();
    expect(screen.getByText(en.timeline.peerReplied)).toBeInTheDocument();
    expect(
      screen.getAllByRole("link", {
        name: "Update loom to paged tool listing",
      }),
    ).toHaveLength(2);
    expect(screen.getByText("2 of 4")).toBeInTheDocument();
    expect(screen.getByText(/testdb.New hands every/)).toBeInTheDocument();
  });

  it("shows live text while it is written", () => {
    const folded = foldEvents(
      stateOf([], [{ blockId: "b", text: "Half a **sentence** and `co" }]),
    );
    const { container } = show(folded, true);
    expect(container.querySelector(".answer.live")).toHaveTextContent(
      "Half a sentence and `co",
    );
  });
});

// A running turn: an intro text, then steps; every fifth step follows a text
// of the agent's.
function running(steps: number, extra: TypedEvent[] = []): Folded {
  const events: TypedEvent[] = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
  ];
  let seq = 2;
  for (let i = 1; i <= steps; i++) {
    if (i % 5 === 1) {
      events.push(
        mk(
          "assistant.text",
          { blockId: `x:${i}`, text: `Note before step ${i}.` },
          { seq: seq++, turn: "t" },
        ),
      );
    }
    events.push(
      mk(
        "tool.started",
        { toolId: `s${i}`, name: "Bash", kind: "bash", command: `step ${i}` },
        { seq: seq++, turn: "t" },
      ),
    );
    if (i < steps) {
      events.push(
        mk(
          "tool.finished",
          { toolId: `s${i}`, status: "ok" },
          {
            seq: seq++,
            turn: "t",
          },
        ),
      );
    }
  }
  return foldEvents(stateOf([...events, ...extra]));
}

describe("Timeline while a turn runs", () => {
  const head = () => screen.getByRole("button", { name: /^Working for / });

  it("folds the steps on one line that shows the latest", () => {
    const { rerender } = show(running(3), true);
    expect(head()).toHaveAttribute("aria-expanded", "false");
    expect(head()).toHaveTextContent(/ · Running step 3$/);
    expect(screen.queryByTestId("tool:s1")).toBeNull();
    rerender(<Timeline sessionId="s1" folded={running(4)} working />);
    expect(head()).toHaveAttribute("aria-expanded", "false");
    expect(head()).toHaveTextContent(/ · Running step 4$/);
    expect(screen.queryByTestId("tool:s4")).toBeNull();
    // The line is the working indicator: no second one below it.
    expect(document.querySelector(".working")).toBeNull();
    expect(head().querySelector(".dots")).not.toBeNull();
    expect(document.querySelectorAll(".dots")).toHaveLength(1);
    expect(document.querySelectorAll(".spin")).toHaveLength(0);
  });

  it("keeps the owner's choice as steps arrive", () => {
    const { rerender } = show(running(6), true);
    fireEvent.click(head());
    expect(head()).toHaveAttribute("aria-expanded", "true");
    expect(row("tool:s6")).toBeVisible();
    rerender(<Timeline sessionId="s1" folded={running(8)} working />);
    expect(head()).toHaveAttribute("aria-expanded", "true");
    expect(row("tool:s8")).toBeVisible();
    fireEvent.click(head());
    rerender(<Timeline sessionId="s1" folded={running(9)} working />);
    expect(head()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("tool:s9")).toBeNull();
  });
});

describe("Timeline task bookends", () => {
  it("shows a task's end on its call, a lone task as a quiet row", () => {
    const pt = (name: string, raw: object, seq: number, parent?: string) =>
      mk(
        "provider.passthrough",
        { provider: "claude", name, raw: { type: "system", ...raw } },
        { seq, turn: "t", ...(parent && { parentTool: parent }) },
      );
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          mk(
            "tool.started",
            {
              toolId: "ag",
              name: "Agent",
              kind: "subagent",
              description: "review",
            },
            { seq: 2, turn: "t" },
          ),
          pt(
            "system/task_started",
            { subtype: "task_started", task_id: "k", tool_use_id: "ag" },
            3,
            "ag",
          ),
          mk(
            "tool.finished",
            { toolId: "ag", status: "ok" },
            { seq: 4, turn: "t" },
          ),
          pt(
            "system/task_notification",
            {
              subtype: "task_notification",
              task_id: "k",
              tool_use_id: "ag",
              status: "failed",
              summary: "Agent crashed",
            },
            5,
            "ag",
          ),
          pt(
            "system/task_started",
            {
              subtype: "task_started",
              task_id: "w",
              description: "watch the logs",
              is_backgrounded: true,
            },
            6,
          ),
        ]),
      ),
      true,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    expect(row("tool:ag")).toHaveTextContent("Subagent reviewfailed");
    expect(row("tool:ag")).toHaveAttribute("title", "Agent crashed");
    expect(row("task:w:6")).toHaveTextContent(
      "Background task watch the logsrunning in background",
    );
    expect(row("task:w:6").querySelector(".spin")).not.toBeNull();
    expect(screen.queryByText(en.timeline.passthrough)).toBeNull();
  });
});

describe("Timeline scroll", () => {
  // jsdom has no layout: the scroller's sizes are set by hand.
  function layout(el: HTMLElement, height: { scroll: number }) {
    let top = 0;
    Object.defineProperty(el, "clientHeight", {
      value: 500,
      configurable: true,
    });
    Object.defineProperty(el, "scrollHeight", {
      get: () => height.scroll,
      configurable: true,
    });
    Object.defineProperty(el, "scrollTop", {
      get: () => top,
      set: (v: number) => {
        top = Math.max(0, Math.min(v, height.scroll - 500));
      },
      configurable: true,
    });
  }
  const scrollTo = (el: HTMLElement, top: number) => {
    el.scrollTop = top;
    fireEvent.scroll(el);
  };

  it("follows at the bottom, leaves the owner where they read", () => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    const at = (n: number) =>
      rerender(<Timeline sessionId="s1" folded={running(n)} working />);

    // At the bottom: new content pulls the view along.
    at(3);
    expect(el.scrollTop).toBe(1500);
    height.scroll = 2400;
    at(4);
    expect(el.scrollTop).toBe(1900);

    // A small scroll up is reading: nothing moves under them.
    scrollTo(el, 1880);
    height.scroll = 2800;
    at(5);
    expect(el.scrollTop).toBe(1880);

    // Back at the bottom: following again.
    scrollTo(el, 2300);
    height.scroll = 3000;
    at(6);
    expect(el.scrollTop).toBe(2500);

    // Opening a group is reading too: the view stays where they clicked.
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    height.scroll = 3600;
    at(7);
    expect(el.scrollTop).toBe(2500);
  });

  it("goes to the end on the owner's own send, wherever they read", () => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    const at = (n: number, pinAt: number) =>
      rerender(
        <Timeline sessionId="s1" folded={running(n)} working pinAt={pinAt} />,
      );
    at(3, 0);
    expect(el.scrollTop).toBe(1500);
    fireEvent.wheel(el, { deltaY: -120 });
    scrollTo(el, 600);
    height.scroll = 2400;
    at(4, 0);
    expect(el.scrollTop).toBe(600);
    // The same count again is no send: the view stays.
    at(4, 0);
    expect(el.scrollTop).toBe(600);
    // A send: to the end, and following from there.
    at(4, 1);
    expect(el.scrollTop).toBe(1900);
    height.scroll = 2800;
    at(5, 1);
    expect(el.scrollTop).toBe(2300);
  });

  describe("at a waiting card", () => {
    afterEach(() => vi.restoreAllMocks());
    // jsdom has no layout: a card's place in the scroll content, in px. Its
    // screen top follows the scroller's scroll, as a rendered card's would.
    // groups: after-slot waiting groups by their data-waits value.
    function place(
      tops: Record<string, number>,
      groups: Record<string, number> = {},
    ) {
      const original = HTMLElement.prototype.getBoundingClientRect;
      vi.spyOn(
        HTMLElement.prototype,
        "getBoundingClientRect",
      ).mockImplementation(function (this: HTMLElement) {
        const rect = original.call(this);
        const top =
          this.dataset.testid !== undefined
            ? tops[this.dataset.testid]
            : groups[this.dataset.waits ?? ""];
        if (top === undefined) return rect;
        const sc = this.closest<HTMLElement>(".timeline");
        return { ...rect, top: top - (sc?.scrollTop ?? 0) } as DOMRect;
      });
    }
    const question = (requestId: string, seq = 20, turn = "t") =>
      mk(
        "question.asked",
        {
          requestId,
          questions: [
            { id: "a", text: "Which?", multiSelect: false, options: [] },
          ],
        },
        { seq, turn },
      );
    // Content tall enough to scroll, then the requests after it; the session
    // waits on the owner unless a test says otherwise.
    const events = (
      cards: TypedEvent[],
      status: "question" | "plan" | "approval" | "done" = "question",
    ) => [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      ...Array.from({ length: 12 }, (_, i) =>
        mk(
          "assistant.text",
          { blockId: `x${i}`, text: `Text ${i}` },
          { seq: 2 + i, turn: "t" },
        ),
      ),
      ...cards,
      mk("session.status", { status }, { seq: 30, turn: "t" }),
    ];
    const hidden = (
      cards: TypedEvent[] = [],
      status?: "question" | "plan" | "approval" | "done",
    ) => foldEvents({ ...stateOf(events(cards, status)), replayTo: 999 });
    const revealed = (
      cards: TypedEvent[] = [],
      status?: "question" | "plan" | "approval" | "done",
    ) => {
      const s = stateOf(events(cards, status));
      return foldEvents(
        reduceStream(
          { ...s, replayTo: 999 },
          { type: "event", event: mk("stream.caught_up", { seq: s.lastSeq }) },
        ),
      );
    };
    const view = (folded: Folded) => (
      <Timeline sessionId="s1" folded={folded} working={false} />
    );

    it("opens at a tall waiting question's start, not its end", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      // A following view would have gone to the end: this one stays.
      height.scroll = 2600;
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
    });

    it("follows at the end again once a held card is answered", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
    });
  });
});

describe("Timeline live region", () => {
  it("announces the state of work, not each step", () => {
    const { rerender } = show(running(3), true);
    const region = screen.getByRole("status");
    // Working when opened: nothing said until that changes.
    expect(region).toBeEmptyDOMElement();
    rerender(<Timeline sessionId="s1" folded={running(4)} working />);
    expect(screen.getByRole("status")).toBe(region);
    expect(region).toBeEmptyDOMElement();
    const waiting = running(4, [
      mk("session.status", { status: "approval" }, { seq: 90, turn: "t" }),
    ]);
    rerender(<Timeline sessionId="s1" folded={waiting} working={false} />);
    expect(region).toHaveTextContent(/^Waiting for you$/);
    const over = running(4, [
      mk("session.status", { status: "done" }, { seq: 90, turn: "t" }),
    ]);
    rerender(<Timeline sessionId="s1" folded={over} working={false} />);
    expect(region).toHaveTextContent(/^Done$/);
    expect(screen.getAllByRole("status")).toHaveLength(1);
  });
});

describe("Timeline live region at mount", () => {
  it("stays silent for a session already finished when opened", () => {
    const { rerender } = render(
      <Timeline
        sessionId="s1"
        folded={foldEvents({ ...emptyStream, replayTo: 28 })}
        working={false}
      />,
    );
    const region = screen.getByRole("status");
    expect(region).toBeEmptyDOMElement();
    // The log arrives after mount, read back up to where it stood.
    const demo = fixtureEvents("demo.jsonl");
    for (const n of [10, 21, 28]) {
      rerender(
        <Timeline
          sessionId="s1"
          folded={foldEvents({ ...stateOf(demo.slice(0, n)), replayTo: 28 })}
          working={n === 21}
        />,
      );
      expect(region).toBeEmptyDOMElement();
    }
    // Then the session works again: that is said.
    const more = [
      ...demo,
      mk("turn.started", { messageId: "m" }, { seq: 29, turn: "t-2" }),
      mk("session.status", { status: "working" }, { seq: 30, turn: "t-2" }),
    ];
    rerender(
      <Timeline
        sessionId="s1"
        folded={foldEvents({ ...stateOf(more), replayTo: 28 })}
        working
      />,
    );
    expect(region).toHaveTextContent(/^Working$/);
  });
});

describe("Timeline reveal", () => {
  const demo = fixtureEvents("demo.jsonl");
  // The demo log and status events after it, one seq each.
  const events = [
    ...demo,
    ...Array.from({ length: 60 }, (_, i) =>
      mk("session.status", { status: "working" }, { seq: 29 + i }),
    ),
  ];
  const at = (n: number, replayTo?: number, live: StreamState["live"] = []) =>
    foldEvents({ ...stateOf(events.slice(0, n), live), replayTo });
  const view = (folded: Folded) => (
    <Timeline sessionId="s1" folded={folded} working={false} />
  );
  const log = () => screen.getByRole("log");
  const pending = () => log().classList.contains("tl-pending");
  const wait = (ms: number) => act(() => vi.advanceTimersByTime(ms));

  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("shows once read back to the summary's seq and quiet", () => {
    const { container, rerender } = render(view(at(0, 20)));
    const el = container.querySelector(".timeline") as HTMLElement;
    expect(pending()).toBe(true);
    expect(log()).toHaveAttribute("aria-busy", "true");
    expect(el).toHaveClass("timeline-pending");
    rerender(view(at(10, 20)));
    rerender(view(at(20, 20)));
    // Caught up, not quiet yet.
    expect(pending()).toBe(true);
    wait(100);
    // The log went on past the summary's seq: the gap starts again.
    rerender(view(at(24, 20)));
    wait(100);
    expect(pending()).toBe(true);
    wait(50);
    expect(pending()).toBe(false);
    expect(log()).not.toHaveAttribute("aria-busy");
    expect(el).not.toHaveClass("timeline-pending");
    // Once shown, it stays.
    rerender(view(at(25, 20)));
    expect(pending()).toBe(false);
  });

  it("shows at once with no read-back", () => {
    const { unmount } = render(view(at(10)));
    expect(pending()).toBe(false);
    unmount();
    // An empty log: the summary's seq is 0, nothing to read back.
    render(view(foldEvents({ ...emptyStream, replayTo: 0 })));
    expect(pending()).toBe(false);
  });
});

function Probe({
  id,
  onStatus,
}: {
  id: string;
  onStatus?: (s: string) => void;
}) {
  const state = useSessionStream(id, {
    EventSource: FakeEventSource,
    onStatus,
  });
  return (
    <div>
      <span data-testid="seq">{state.lastSeq}</span>
      <span data-testid="count">{state.events.length}</span>
      <span data-testid="caught">{state.caughtUp ? "yes" : "no"}</span>
      <span data-testid="reading">{state.reading ? "yes" : "no"}</span>
      <span data-testid="live">{state.live.map((b) => b.text).join("|")}</span>
    </div>
  );
}

describe("useSessionStream", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    vi.useFakeTimers();
  });
  afterEach(() => vi.useRealTimers());

  const flushBatch = () => act(() => vi.advanceTimersByTime(16));

  it("feeds the reducer, reports statuses and clears live text on reopen", () => {
    const onStatus = vi.fn();
    const { unmount } = render(<Probe id="s1" onStatus={onStatus} />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of fixtureLines("demo.jsonl").slice(0, 5)) {
        es.emit("flow", line);
      }
    });
    // Statuses are heard with the batch that applies them.
    expect(onStatus).not.toHaveBeenCalled();
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    act(() => es.caughtUp(5));
    expect(onStatus).toHaveBeenCalledWith("working");
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
    act(() => {
      es.emit("flow", mk("assistant.text_delta", { blockId: "b", text: "Hi" }));
    });
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
    flushBatch();
    expect(screen.getByTestId("live")).toHaveTextContent("Hi");
    act(() => es.open());
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
    unmount();
    expect(es.closed).toBe(true);
  });

  it("shows a session opened before at once and streams only what is new", () => {
    const lines = fixtureLines("demo.jsonl");
    const first = render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 5)) es.emit("flow", line);
      es.emit("flow", mk("stream.caught_up", { seq: 5 }));
      es.emit("flow", mk("assistant.text_delta", { blockId: "b", text: "Hi" }));
    });
    flushBatch();
    // A frame still queued at unmount is not kept: it is streamed again.
    act(() => es.emit("flow", lines[5]));
    first.unmount();

    render(<Probe id="s1" />);
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
    expect(screen.getByTestId("count")).toHaveTextContent("5");
    // The new stream says again when it has read the gap back.
    expect(screen.getByTestId("caught")).toHaveTextContent("no");
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
    const again = FakeEventSource.last();
    expect(again).not.toBe(es);
    expect(again.url).toBe("/api/sessions/s1/events?after=5");
    act(() => {
      again.open();
      // The server starts after 5; a replay of 5 would be dropped anyway.
      for (const line of lines.slice(4, 7)) again.emit("flow", line);
    });
    // The gap comes whole, with the end of its read-back.
    flushBatch();
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
    act(() => again.caughtUp(7));
    expect(screen.getByTestId("seq")).toHaveTextContent("7");
    expect(screen.getByTestId("count")).toHaveTextContent("7");
    expect(screen.getByTestId("caught")).toHaveTextContent("yes");
  });

  it("holds a read-back whole until the stream says it is over", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => es.open());
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    // Frames over many batch windows, a live delta among them: none applied.
    for (let i = 0; i < 20; i++) {
      act(() => {
        es.emit("flow", lines[i]);
        vi.advanceTimersByTime(100);
      });
      expect(screen.getByTestId("seq")).toHaveTextContent("0");
      expect(screen.getByTestId("reading")).toHaveTextContent("yes");
    }
    act(() => {
      es.emit("flow", mk("assistant.text_delta", { blockId: "z", text: "Hi" }));
      vi.advanceTimersByTime(100);
    });
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
    act(() => es.caughtUp(20));
    expect(screen.getByTestId("seq")).toHaveTextContent("20");
    expect(screen.getByTestId("count")).toHaveTextContent("20");
    expect(screen.getByTestId("caught")).toHaveTextContent("yes");
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    expect(screen.getByTestId("live")).toHaveTextContent("Hi");
  });

  it("starts another session empty, whatever is remembered", () => {
    const first = render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of fixtureLines("demo.jsonl").slice(0, 5)) {
        es.emit("flow", line);
      }
    });
    flushBatch();
    first.unmount();

    render(<Probe id="s2" />);
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    expect(screen.getByTestId("caught")).toHaveTextContent("no");
    expect(FakeEventSource.last().url).toBe("/api/sessions/s2/events");
  });
});

// Logs keep the modes of their day: a removed mode shows no label, and
// nothing throws.
describe("Timeline of a log with a removed mode", () => {
  it.each(["accept_edits", "full_access", "ask"])("renders %s", (removed) => {
    const mode = removed as never;
    show(
      foldEvents(
        stateOf([
          mk("session.started", {
            provider: "claude",
            model: "m",
            mode,
            cwd: "/",
          }),
          mk("session.settings", { mode }, { seq: 2 }),
          mk("turn.started", { messageId: "m" }, { seq: 3, turn: "t" }),
          mk(
            "plan.proposed",
            { requestId: "p", plan: "1. Go" },
            { seq: 4, turn: "t" },
          ),
          mk(
            "plan.resolved",
            { requestId: "p", decision: "approved", mode },
            { seq: 5, turn: "t" },
          ),
          mk(
            "child.started",
            { session: "c1", title: "Kid", repos: ["dev/loom"], mode },
            { seq: 6, turn: "t" },
          ),
          mk(
            "permission.requested",
            {
              requestId: "r",
              tool: "Bash",
              kind: "command",
              command: "ls",
              mode,
              canAlwaysAllow: false,
            },
            { seq: 7, turn: "t" },
          ),
        ]),
      ),
      true,
    );
    // The outcome alone: no mode follows it.
    expect(screen.getByText(en.timeline.planApproved)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Kid" })).toBeInTheDocument();
    expect(row("perm:r").querySelector(".cwd")).toBeNull();
  });
});

describe("Timeline with a preview of the log's end", () => {
  const turn = (seq: number, text: string, turnId: string) => [
    mk("turn.started", {}, { seq, turn: turnId }),
    mk(
      "assistant.text",
      { blockId: `b${seq}`, text },
      { seq: seq + 1, turn: turnId },
    ),
  ];
  const tailEvents = turn(5000, "the last answer", "t-9");
  const preview = foldEvents({ ...stateOf(tailEvents), lastSeq: 5001 });

  it("shows the preview while the read-back hides the timeline, then the timeline", () => {
    const reading = foldEvents({
      ...emptyStream,
      replayTo: 5001,
      reading: true,
    });
    const { rerender } = render(
      <Timeline
        sessionId="s1"
        folded={reading}
        working={false}
        preview={preview}
      />,
    );
    expect(screen.getByText("the last answer")).toBeInTheDocument();
    expect(screen.getByRole("log")).not.toHaveClass("tl-pending");
    expect(screen.getByText(en.timeline.previewEarlier)).toBeInTheDocument();
    expect(screen.getByRole("log")).toHaveAttribute("aria-busy", "true");
    const all = foldEvents({
      ...stateOf([...turn(1, "the first answer", "t-1"), ...tailEvents]),
      caughtUp: true,
    });
    rerender(
      <Timeline
        sessionId="s1"
        folded={all}
        working={false}
        preview={preview}
      />,
    );
    expect(screen.getByText("the first answer")).toBeInTheDocument();
    expect(screen.queryByText(en.timeline.previewEarlier)).toBeNull();
    expect(screen.getByRole("log")).not.toHaveAttribute("aria-busy");
  });
});

describe("Timeline with items its parent lays out", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });
  // jsdom has no layout: the scroller's sizes are set by hand.
  function layout(el: HTMLElement, height: { scroll: number }) {
    let top = 0;
    Object.defineProperty(el, "clientHeight", {
      value: 500,
      configurable: true,
    });
    Object.defineProperty(el, "scrollHeight", {
      get: () => height.scroll,
      configurable: true,
    });
    Object.defineProperty(el, "scrollTop", {
      get: () => top,
      set: (v: number) => {
        top = Math.max(0, Math.min(v, height.scroll - 500));
      },
      configurable: true,
    });
  }
  const scrollTo = (el: HTMLElement, top: number) => {
    el.scrollTop = top;
    fireEvent.scroll(el);
  };
  // Places in the scroll content, in px: the follow-end marker's bottom edge,
  // the dock's height, cards' tops by test id. Screen positions follow the
  // scroller's scroll, as rendered ones would. Changed in place by a test.
  interface Geo {
    mark?: number;
    dock?: number;
    cards?: Record<string, number>;
  }
  function place(geo: Geo) {
    const original = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
      function (this: HTMLElement) {
        const rect = original.call(this);
        const scrolled = this.closest<HTMLElement>(".timeline")?.scrollTop ?? 0;
        if (this.hasAttribute("data-follow-end") && geo.mark !== undefined) {
          return {
            ...rect,
            top: geo.mark - 100 - scrolled,
            bottom: geo.mark - scrolled,
          } as DOMRect;
        }
        if (this.classList.contains("dock")) {
          return { ...rect, height: geo.dock ?? 0 } as DOMRect;
        }
        const card =
          this.dataset.testid !== undefined
            ? geo.cards?.[this.dataset.testid]
            : undefined;
        if (card !== undefined) {
          return { ...rect, top: card - scrolled } as DOMRect;
        }
        return rect;
      },
    );
  }
  // The items in a station marked as the follow end, a later one below it.
  const stations =
    (marked = true) =>
    (
      items: TimelineItem[],
      renderItem: (item: TimelineItem) => ReactNode,
    ): ReactNode => (
      <>
        <section
          className="station"
          {...(marked ? { "data-follow-end": "" } : {})}
        >
          {items.map(renderItem)}
        </section>
        <section className="later">Later station</section>
      </>
    );
  const composer = <textarea aria-label="Message" />;

  it("hands its items to the parent, each rendered as in the list", () => {
    const folded = running(3);
    const seen: TimelineItem[][] = [];
    render(
      <Timeline
        sessionId="s1"
        folded={folded}
        working
        renderItems={(items, renderItem) => {
          seen.push(items);
          return stations()(items, renderItem);
        }}
      />,
    );
    expect(seen[seen.length - 1]).toEqual(folded.items);
    const station = document.querySelector(".station") as HTMLElement;
    expect(within(station).getByTestId("turn:t")).toBeInTheDocument();
    expect(
      within(station).getByText("Note before step 1."),
    ).toBeInTheDocument();
    expect(
      within(station).getByRole("button", { name: /^Working for / }),
    ).toBeInTheDocument();
    expect(screen.getByText("Later station")).toBeInTheDocument();
  });

  it("follows with the marker's end above the dock, the rest below reachable", () => {
    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        renderItems={stations()}
      />
    );
    const { container, rerender } = render(view(2));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    // The marker's bottom (1200) sits at the dock's top: 500 - 100 above
    // the view's bottom.
    rerender(view(3));
    expect(el.scrollTop).toBe(800);
    geo.mark = 1500;
    height.scroll = 2400;
    rerender(view(4));
    expect(el.scrollTop).toBe(1100);

    // A wheel down past it reads the later content, before its scroll event.
    fireEvent.wheel(el, { deltaY: 120 });
    el.scrollTop = 1200;
    rerender(view(5));
    expect(el.scrollTop).toBe(1200);
    // Further down: still reading, nothing pulls the view back up.
    scrollTo(el, 1500);
    geo.mark = 1600;
    rerender(view(6));
    expect(el.scrollTop).toBe(1500);

    // Back at the marker: following again.
    scrollTo(el, 1200);
    geo.mark = 1700;
    rerender(view(7));
    expect(el.scrollTop).toBe(1300);
  });

  it("follows the content's end without a marker, as without renderItems", () => {
    const { container, rerender } = render(
      <Timeline
        sessionId="s1"
        folded={running(2)}
        working
        renderItems={stations(false)}
      />,
    );
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    rerender(
      <Timeline
        sessionId="s1"
        folded={running(3)}
        working
        renderItems={stations(false)}
      />,
    );
    expect(el.scrollTop).toBe(1500);
    // A wheel down at the end leaves nothing: there is nothing below.
    fireEvent.wheel(el, { deltaY: 120 });
    height.scroll = 2400;
    rerender(
      <Timeline
        sessionId="s1"
        folded={running(4)}
        working
        renderItems={stations(false)}
      />,
    );
    expect(el.scrollTop).toBe(1900);
  });

  it("goes back to the marker and follows it on the owner's send", () => {
    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    const view = (n: number, pinAt: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        pinAt={pinAt}
        renderItems={stations()}
      />
    );
    const { container, rerender } = render(view(2, 0));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    rerender(view(3, 0));
    expect(el.scrollTop).toBe(800);
    fireEvent.wheel(el, { deltaY: -120 });
    scrollTo(el, 400);
    rerender(view(4, 0));
    expect(el.scrollTop).toBe(400);
    // A send: to the marker, and following it from there.
    rerender(view(4, 1));
    expect(el.scrollTop).toBe(800);
    geo.mark = 1300;
    rerender(view(5, 1));
    expect(el.scrollTop).toBe(900);
  });

  it("follows again after a wheel down in steps that jump over the marker, the rest still reachable", () => {
    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        renderItems={stations()}
      />
    );
    const { container, rerender } = render(view(2));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2400 };
    layout(el, height);
    rerender(view(3));
    expect(el.scrollTop).toBe(800);
    fireEvent.wheel(el, { deltaY: -120 });
    scrollTo(el, 350);
    rerender(view(4));
    expect(el.scrollTop).toBe(350);
    // 100 px a step: 750, then 850, never the target (800) itself.
    for (const top of [450, 550, 650, 750, 850]) {
      fireEvent.wheel(el, { deltaY: 100 });
      scrollTo(el, top);
    }
    geo.mark = 1300;
    rerender(view(5));
    expect(el.scrollTop).toBe(900);
    // Below the target, a scroll from there reads on: nothing pulls back.
    fireEvent.wheel(el, { deltaY: 100 });
    scrollTo(el, 1000);
    rerender(view(6));
    expect(el.scrollTop).toBe(1000);
    fireEvent.wheel(el, { deltaY: 100 });
    scrollTo(el, 1500);
    rerender(view(7));
    expect(el.scrollTop).toBe(1500);
  });

  it("hands the working row to the parent's layout and shows it only there", () => {
    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    // The turn runs, its last item is text: the working row shows, placed
    // by the parent inside its station.
    const text = (n: number) =>
      running(2, [
        mk(
          "assistant.text",
          { blockId: `after${n}`, text: `After ${n}.` },
          { seq: 100 + n, turn: "t" },
        ),
      ]);
    const handed: ReactNode[] = [];
    const placed = (
      items: TimelineItem[],
      renderItem: (item: TimelineItem) => ReactNode,
      _waiting: ReadonlySet<string>,
      working: ReactNode,
    ): ReactNode => {
      handed.push(working);
      return (
        <>
          <section className="station">
            {items.map(renderItem)}
            {working}
            <i data-follow-end="" />
          </section>
          <section className="later">Later station</section>
        </>
      );
    };
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={text(n)}
        working
        dock={composer}
        renderItems={placed}
      />
    );
    const { container, rerender } = render(view(1));
    const el = container.querySelector(".timeline") as HTMLElement;
    expect(handed[handed.length - 1]).not.toBeNull();
    expect(el.querySelectorAll(".working")).toHaveLength(1);
    expect(el.querySelector(".station > .working")).not.toBeNull();
    const height = { scroll: 2400 };
    layout(el, height);
    rerender(view(2));
    // Following keeps the marker's bottom (1200) at the dock's top.
    expect(el.scrollTop).toBe(800);
    // Not working: the parent gets none.
    rerender(
      <Timeline
        sessionId="s1"
        folded={text(3)}
        working={false}
        dock={composer}
        renderItems={placed}
      />,
    );
    expect(handed[handed.length - 1]).toBeNull();
    expect(el.querySelector(".working")).toBeNull();
  });

  it("rests at a waiting card the after slot shows below the marker", () => {
    // The after slot changes without a render of the timeline: its
    // ResizeObserver sees it.
    const resized: (() => void)[] = [];
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: () => void) {
          resized.push(cb);
        }
        observe() {}
        disconnect() {}
      },
    );
    const resize = () => act(() => resized.forEach((cb) => cb()));
    const geo: Geo = { mark: 1200, dock: 100, cards: { asks: 1600 } };
    place(geo);
    const card = (
      <div data-waits="c1" data-testid="asks">
        A started session asks
      </div>
    );
    const view = (n: number, waits: boolean) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        renderItems={stations()}
        after={waits ? card : undefined}
      />
    );
    const { container, rerender } = render(view(2, false));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2400 };
    layout(el, height);
    rerender(view(3, false));
    expect(el.scrollTop).toBe(800);
    // The card's start at the view's top, below the marker's target.
    rerender(view(4, true));
    resize();
    expect(el.scrollTop).toBe(1560);
    rerender(view(5, true));
    resize();
    expect(el.scrollTop).toBe(1560);
    // Answered: back to following the marker.
    rerender(view(6, false));
    resize();
    expect(el.scrollTop).toBe(800);
  });

  it("measures the marker once between two renders, however often the view scrolls, and not at all without a parent's layout", () => {
    const spy = vi.spyOn(Element.prototype, "querySelectorAll");
    const scans = () =>
      spy.mock.calls.filter(([sel]) => sel === "[data-follow-end]").length;
    const style = vi.spyOn(window, "getComputedStyle");
    const fades = () =>
      style.mock.calls.filter(([, pseudo]) => pseudo === "::before").length;
    const plain = render(
      <Timeline sessionId="s1" folded={running(3)} working />,
    );
    const el = plain.container.querySelector(".timeline") as HTMLElement;
    layout(el, { scroll: 2000 });
    spy.mockClear();
    scrollTo(el, 400);
    expect(scans()).toBe(0);
    plain.unmount();

    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        renderItems={stations()}
      />
    );
    const laid = render(view(2));
    const el2 = laid.container.querySelector(".timeline") as HTMLElement;
    layout(el2, { scroll: 2000 });
    laid.rerender(view(3));
    expect(el2.scrollTop).toBe(800);
    spy.mockClear();
    style.mockClear();
    // Scrolls, wheels and keys between two renders: the render's measure.
    for (const top of [700, 600, 500, 600, 700, 900, 1000, 800]) {
      fireEvent.wheel(el2, { deltaY: top > el2.scrollTop ? 100 : -100 });
      scrollTo(el2, top);
      if (top === 600) fireEvent.keyDown(el2, { key: "ArrowDown" });
    }
    expect(scans()).toBe(0);
    expect(fades()).toBe(0);
    // Back at the marker, following: the next render measures again, once.
    laid.rerender(view(4));
    expect(el2.scrollTop).toBe(800);
    expect(scans()).toBe(1);
    expect(fades()).toBe(1);
  });

  it("keeps the marker's end clear of the dock's fade, its height read from the style", () => {
    const geo: Geo = { mark: 1200, dock: 100 };
    place(geo);
    const original = window.getComputedStyle.bind(window);
    vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) =>
      pseudo === "::before" && el.classList.contains("dock")
        ? ({ height: "32px" } as CSSStyleDeclaration)
        : original(el, pseudo),
    );
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={composer}
        renderItems={stations()}
      />
    );
    const { container, rerender } = render(view(2));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    // The marker's bottom (1200) sits above the dock (100) and its fade
    // (32): 500 - 132 above the view's bottom.
    rerender(view(3));
    expect(el.scrollTop).toBe(832);
    geo.mark = 1500;
    height.scroll = 2400;
    rerender(view(4));
    expect(el.scrollTop).toBe(1132);
  });

  it("shows the live line on the running group's last piece the parent split off", () => {
    // The parent splits the running group in two: the first piece ends,
    // the last keeps the group's state and its key with "@".
    const split = (
      items: TimelineItem[],
      renderItem: (item: TimelineItem) => ReactNode,
    ): ReactNode =>
      items.flatMap((item): ReactNode[] => {
        if (item.type !== "fold" || !item.running) return [renderItem(item)];
        const head = {
          ...item,
          running: false,
          latest: false,
          rows: item.rows.slice(0, 1),
        };
        const rest = {
          ...item,
          key: `${item.key}@9`,
          rows: item.rows.slice(1),
        };
        return [
          <section key="a" className="first">
            {renderItem(head)}
          </section>,
          <section key="b" className="last">
            {renderItem(rest)}
          </section>,
        ];
      });
    render(
      <Timeline
        sessionId="s1"
        folded={running(3)}
        working
        renderItems={split}
      />,
    );
    const first = document.querySelector(".first") as HTMLElement;
    const last = document.querySelector(".last") as HTMLElement;
    expect(
      within(last).getByRole("button", { name: /^Working for / }),
    ).toBeInTheDocument();
    expect(
      within(first).queryByRole("button", { name: /^Working for / }),
    ).toBeNull();
    // One live indication: none at the bottom besides.
    expect(
      screen.getAllByRole("button", { name: /^Working for / }),
    ).toHaveLength(1);
  });

  describe("at a waiting card inside the parent's markup", () => {
    const events = (cards: TypedEvent[]) => [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      ...Array.from({ length: 12 }, (_, i) =>
        mk(
          "assistant.text",
          { blockId: `x${i}`, text: `Text ${i}` },
          { seq: 2 + i, turn: "t" },
        ),
      ),
      ...cards,
      mk("session.status", { status: "question" }, { seq: 30, turn: "t" }),
    ];
    const question = mk(
      "question.asked",
      {
        requestId: "q",
        questions: [
          { id: "a", text: "Which?", multiSelect: false, options: [] },
        ],
      },
      { seq: 20, turn: "t" },
    );
    const hidden = (cards: TypedEvent[]) =>
      foldEvents({ ...stateOf(events(cards)), replayTo: 999 });
    const revealed = (cards: TypedEvent[]) => {
      const s = stateOf(events(cards));
      return foldEvents(
        reduceStream(
          { ...s, replayTo: 999 },
          { type: "event", event: mk("stream.caught_up", { seq: s.lastSeq }) },
        ),
      );
    };
    // Every item in a wrapper of its own, inside a station.
    const nested = (
      items: TimelineItem[],
      renderItem: (item: TimelineItem) => ReactNode,
    ) => (
      <section className="station">
        {items.map((item) => (
          <div key={item.key} className="wrap">
            {renderItem(item)}
          </div>
        ))}
      </section>
    );
    const view = (folded: Folded) => (
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        renderItems={nested}
      />
    );

    it("opens at the card's start and holds it until it is answered", () => {
      place({ cards: { "question:q": 600 } });
      const { container, rerender } = render(view(hidden([question])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([question])));
      expect(screen.getByTestId("question:q").closest(".wrap")).not.toBeNull();
      expect(el.scrollTop).toBe(560);
      height.scroll = 2600;
      rerender(view(revealed([question])));
      expect(el.scrollTop).toBe(560);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(2100);
    });
  });
});
