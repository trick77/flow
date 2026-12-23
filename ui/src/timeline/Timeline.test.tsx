import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { fixtureEvents, fixtureLines, mk } from "../test/flowEvents";
import { foldEvents, type Folded, withPreviews } from "./fold";
import { RevealContext, type Reveal } from "./reveal";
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
    // clock. A command that exited with a code is no failed step.
    fireEvent.click(screen.getByRole("button", { name: "4 steps" }));
    fireEvent.click(
      screen.getByRole("button", {
        name: line("Worked for 6m 40s", "3 steps"),
      }),
    );
    expect(row("tool:toolu_03").querySelector(".tsrc.bad")).toBeNull();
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

  const jump = () => screen.queryByRole("button", { name: "Jump to latest" });

  it("shows an arrow away from the end that leads back there", () => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    // No layout yet (hidden under a page): no arrow.
    expect(jump()).toBeNull();
    const height = { scroll: 2000 };
    layout(el, height);
    const at = (n: number) =>
      rerender(<Timeline sessionId="s1" folded={running(n)} working />);
    at(3);
    expect(el.scrollTop).toBe(1500);
    expect(jump()).toBeNull();
    // 48px from the end is still there, one more is away.
    scrollTo(el, 1452);
    expect(jump()).toBeNull();
    scrollTo(el, 1451);
    expect(jump()).toBeInTheDocument();
    // Text arriving below leaves the reader and the arrow.
    height.scroll = 2400;
    at(4);
    expect(el.scrollTop).toBe(1451);
    expect(jump()).toBeInTheDocument();
    // The arrow: to the end, gone, and following from there.
    fireEvent.click(jump()!);
    expect(el.scrollTop).toBe(1900);
    expect(jump()).toBeNull();
    height.scroll = 2800;
    at(5);
    expect(el.scrollTop).toBe(2300);
    expect(jump()).toBeNull();
    // The owner's own way back takes it down too.
    scrollTo(el, 1000);
    expect(jump()).toBeInTheDocument();
    scrollTo(el, 2300);
    expect(jump()).toBeNull();
  });

  it("puts the arrow in the dock when the timeline holds the composer", () => {
    const view = (n: number) => (
      <Timeline
        sessionId="s1"
        folded={running(n)}
        working
        dock={<textarea aria-label="composer" />}
      />
    );
    const { container, rerender } = render(view(2));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    rerender(view(3));
    scrollTo(el, 600);
    expect(jump()?.closest(".dock")).not.toBeNull();
    // A press on it leaves the focus in the composer.
    const composer = screen.getByLabelText("composer");
    composer.focus();
    expect(fireEvent.mouseDown(jump()!)).toBe(false);
    fireEvent.click(jump()!);
    expect(composer).toHaveFocus();
    expect(el.scrollTop).toBe(1500);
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

    it("shows the arrow at a held card; it lets go and follows", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      fireEvent.click(jump()!);
      expect(el.scrollTop).toBe(1500);
      expect(jump()).toBeNull();
      height.scroll = 2600;
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(2100);
      // A further card does not take the view back to the first.
      const q2 = question("q2", 21);
      place({ "question:q": 600, "question:q2": 2400 });
      height.scroll = 3000;
      rerender(view(revealed([q, q2])));
      expect(el.scrollTop).toBe(2500);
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

describe("Timeline after slot", () => {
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
  // Cards' tops in the scroll content by test id, in px. Screen positions
  // follow the scroller's scroll, as rendered ones would.
  function place(cards: Record<string, number>) {
    const original = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
      function (this: HTMLElement) {
        const rect = original.call(this);
        const scrolled = this.closest<HTMLElement>(".timeline")?.scrollTop ?? 0;
        const card =
          this.dataset.testid !== undefined
            ? cards[this.dataset.testid]
            : undefined;
        return card !== undefined
          ? ({ ...rect, top: card - scrolled } as DOMRect)
          : rect;
      },
    );
  }
  const composer = <textarea aria-label="Message" />;

  it("rests at a waiting card the after slot shows", () => {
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
    place({ asks: 1600 });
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
        after={waits ? card : undefined}
      />
    );
    const { container, rerender } = render(view(2, false));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2400 };
    layout(el, height);
    rerender(view(3, false));
    expect(el.scrollTop).toBe(1900);
    // The card's start at the view's top.
    rerender(view(4, true));
    resize();
    expect(el.scrollTop).toBe(1560);
    rerender(view(5, true));
    resize();
    expect(el.scrollTop).toBe(1560);
    // Answered: back to following the end.
    rerender(view(6, false));
    resize();
    expect(el.scrollTop).toBe(1900);
  });

  it("brings a call asked for into view: its section and group open, the view rests at it", async () => {
    const T = "2026-12-15T06:00:00Z";
    const go = { messageId: "m1", text: "Build it", origin: "user" as const };
    const course = {
      steps: [
        { id: "plan", state: "done", round: 1 },
        { id: "units", state: "running", round: 1 },
      ],
      spans: [
        { step: "plan", seq: 1, at: T, end: T },
        { step: "units", seq: 5, at: T },
      ],
    };
    // The call stands in the plan's section, folded: the owner's last word
    // came after it.
    const folded = foldEvents(
      stateOf([
        mk("message.user", go, { seq: 1 }),
        mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t" }),
        mk(
          "tool.started",
          {
            toolId: "u1",
            name: "Agent",
            kind: "subagent",
            description: "Bern",
          },
          { seq: 3, turn: "t" },
        ),
        mk(
          "message.user",
          { ...go, text: "Next", messageId: "m2" },
          { seq: 5 },
        ),
        mk("assistant.text", { blockId: "b", text: "Units." }, { seq: 6 }),
        mk("course.updated", course as never, { seq: 7 }),
      ]),
    );
    place({ "tool:u1": 700 });
    const view = (ask?: Reveal) => (
      <RevealContext.Provider value={ask}>
        <Timeline sessionId="s1" folded={folded} working dock={composer} />
      </RevealContext.Provider>
    );
    const { container, rerender } = render(view());
    const el = container.querySelector(".timeline") as HTMLElement;
    layout(el, { scroll: 2400 });
    rerender(view());
    expect(el.scrollTop).toBe(1900);
    expect(screen.queryByTestId("tool:u1")).toBeNull();
    // A call the log does not hold moves nothing.
    rerender(view({ toolId: "gone", n: 1 }));
    expect(screen.queryByTestId("tool:u1")).toBeNull();
    expect(el.scrollTop).toBe(1900);
    rerender(view({ toolId: "u1", n: 2 }));
    expect(row("tool:u1")).toBeInTheDocument();
    // Its start below the top fade, and the view stays there.
    await waitFor(() => expect(el.scrollTop).toBe(660));
    rerender(view({ toolId: "u1", n: 2 }));
    expect(el.scrollTop).toBe(660);
    // Marked as the one shown after the view came to rest, for as long as
    // the ask stands; another pick drops the ask and the mark.
    expect(row("tool:u1")).toHaveClass("shown");
    expect(row("tool:u1")).toHaveAttribute("aria-current", "true");
    rerender(view());
    expect(row("tool:u1")).not.toHaveClass("shown");
    expect(row("tool:u1")).not.toHaveAttribute("aria-current");
  });
});

describe("Timeline in time", () => {
  const T = "2026-12-15T06:00:00Z";
  const go = { messageId: "m1", text: "Build it", origin: "user" as const };
  const units = (state: "running" | "done") => ({
    steps: [{ id: "units", state: "running", round: 1 }],
    spans: [{ step: "units", seq: 1, at: T }],
    units: [{ id: "u1", step: "units", title: "Bern", state, at: T }],
  });
  const order = (container: HTMLElement) =>
    [
      ...container.querySelectorAll(
        ".mk, .u-msg, .res, .trace, [data-testid], .after",
      ),
    ].map((el) =>
      el.classList.contains("mk")
        ? "marker"
        : el.classList.contains("res-old")
          ? "result-line"
          : el.classList.contains("res")
            ? "result"
            : el.classList.contains("trace")
              ? "trace"
              : el.classList.contains("after")
                ? "after"
                : el.classList.contains("u-msg")
                  ? "user"
                  : (el.getAttribute("data-testid") ?? ""),
    );

  it("lays the course out in time: a marker, the newest result in full, an older one as one line", () => {
    const folded = foldEvents(
      stateOf([
        mk("message.user", go, { seq: 1 }),
        mk("course.updated", units("running") as never, { seq: 2 }),
        mk("assistant.text", { blockId: "b", text: "Bern runs." }, { seq: 3 }),
        mk("course.updated", units("done") as never, { seq: 4 }),
      ]),
    );
    const { container } = show(folded);
    expect(order(container)).toEqual([
      "marker",
      "user",
      "result-line",
      "result",
    ]);
    expect(screen.getByText("Bern runs.")).toBeInTheDocument();
  });

  it("plain, tells the talk alone: no marker, no result, nothing folded away", () => {
    const plan = {
      steps: [
        { id: "plan", state: "done", round: 1 },
        { id: "units", state: "running", round: 1 },
      ],
      spans: [
        { step: "plan", seq: 2, at: T, end: T },
        { step: "units", seq: 4, at: T },
      ],
      units: [{ id: "u1", step: "units", title: "Bern", state: "done", at: T }],
    };
    const folded = foldEvents(
      stateOf([
        mk("message.user", go, { seq: 1 }),
        mk("assistant.text", { blockId: "a", text: "The plan." }, { seq: 3 }),
        mk("assistant.text", { blockId: "b", text: "Built." }, { seq: 5 }),
        mk("message.user", { ...go, messageId: "m2" }, { seq: 6 }),
        mk("course.updated", plan as never, { seq: 7 }),
      ]),
    );
    const timeline = (plain: boolean) => (
      <Timeline sessionId="s1" folded={folded} working={false} plain={plain} />
    );
    const { container, rerender } = render(timeline(false));
    expect(order(container)).toContain("marker");
    expect(order(container)).toContain("result");
    expect(screen.queryByText("The plan.")).toBeNull();
    rerender(timeline(true));
    expect(order(container)).toEqual(["user", "user"]);
    expect(screen.getByText("The plan.")).toBeInTheDocument();
    expect(screen.getByText("Built.")).toBeInTheDocument();
  });

  it("folds a section older than the owner's last word, keeps the one holding it open, a click opens", () => {
    const plan = {
      steps: [
        { id: "plan", state: "done", round: 1 },
        { id: "units", state: "running", round: 1 },
      ],
      spans: [
        { step: "plan", seq: 1, at: T, end: T },
        { step: "units", seq: 4, at: T },
      ],
    };
    // The owner's last word at seq: in the plan's section (3) or the
    // units' (5).
    const at = (seq: number) =>
      foldEvents(
        stateOf([
          mk("message.user", go, { seq: 1 }),
          mk("assistant.text", { blockId: "a", text: "The plan." }, { seq: 2 }),
          mk("message.user", { ...go, text: "Next", messageId: "m2" }, { seq }),
          mk("assistant.text", { blockId: "b", text: "Units." }, { seq: 4 }),
          mk("course.updated", plan as never, { seq: 6 }),
        ]),
      );
    const { unmount } = show(at(3));
    expect(screen.getByText("Next")).toBeInTheDocument();
    expect(screen.getByText("The plan.")).toBeInTheDocument();
    unmount();
    show(at(5));
    const [first, second] = screen.getAllByRole("button", {
      expanded: false,
    }) as HTMLElement[];
    expect(second).toBeUndefined();
    expect(screen.queryByText("The plan.")).toBeNull();
    expect(screen.getByText("Next")).toBeInTheDocument();
    fireEvent.click(first);
    expect(screen.getByText("The plan.")).toBeInTheDocument();
  });

  it("never folds away the running group", () => {
    const units = {
      steps: [{ id: "units", state: "running", round: 1 }],
      spans: [{ step: "units", seq: 1, at: T }],
    };
    const folded = foldEvents(
      stateOf([
        mk("course.updated", units as never, { seq: 1 }),
        mk("turn.started", { messageId: "m" }, { seq: 2, turn: "t" }),
        mk(
          "tool.started",
          { toolId: "a", name: "Read", kind: "read", path: "x.ts" },
          { seq: 3, turn: "t" },
        ),
      ]),
    );
    const { container } = show(folded, true);
    const live = () => container.querySelectorAll(".fold, .working");
    expect(live()).toHaveLength(1);
    const marker = container.querySelector(".mk") as HTMLElement;
    fireEvent.click(marker);
    expect(marker).toHaveAttribute("aria-expanded", "false");
    expect(live()).toHaveLength(1);
  });

  // Whatever comes to lie below the group whose call runs, the one live line
  // at the bottom says what the subagent in it does.
  it.each([
    ["nothing", []],
    [
      "a text and a message the UI does not know",
      [
        mk(
          "assistant.text",
          { blockId: "b", text: "Wait." },
          { seq: 9, turn: "t" },
        ),
        mk(
          "provider.passthrough",
          { provider: "claude", name: "system/new", raw: {}, display: "row" },
          { seq: 10, turn: "t" },
        ),
      ],
    ],
  ])(
    "has one live line, the running subagent's, with %s below it",
    (_, below) => {
      const folded = foldEvents(
        stateOf([
          mk("message.user", go, { seq: 1 }),
          mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t" }),
          mk(
            "tool.started",
            {
              toolId: "a",
              name: "Agent",
              kind: "subagent",
              description: "Fix findings",
            },
            { seq: 3, turn: "t" },
          ),
          mk(
            "task.started",
            {
              taskId: "k",
              kind: "agent",
              background: false,
              output: false,
              title: "Fix findings",
            },
            { seq: 4, turn: "t", parentTool: "a" },
          ),
          mk("course.updated", units("running") as never, { seq: 5 }),
          mk(
            "tool.started",
            {
              toolId: "in",
              name: "Bash",
              kind: "bash",
              command: "node check.mjs",
            },
            { seq: 6, turn: "t", parentTool: "a" },
          ),
          mk(
            "task.updated",
            { taskId: "k", usage: { toolUses: 36 } },
            { seq: 7, turn: "t", parentTool: "a" },
          ),
          ...below,
        ]),
      );
      const { container } = show(folded, true);
      const lines = screen.getAllByText(/^Working for /);
      expect(lines).toHaveLength(1);
      const live = lines[0].closest(".fold-head");
      expect(live).toHaveTextContent(
        /Fix findings.*node check\.mjs.*36 tool uses$/,
      );
      const all = [...container.querySelectorAll(".fold-head, .res, .mk")];
      expect(all[all.length - 1]).toBe(live);
    },
  );

  it("says why Claude Code refused a call once its row is opened", () => {
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m1" }, { seq: 1, turn: "t" }),
        mk(
          "tool.started",
          { toolId: "a", name: "Bash", kind: "bash", command: "rm -rf x" },
          { seq: 2, turn: "t" },
        ),
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: "system/permission_denied",
            raw: { tool_use_id: "a", decision_reason: "[Unwanted Actions]" },
            display: "row",
          },
          { seq: 3, turn: "t" },
        ),
        mk(
          "tool.finished",
          { toolId: "a", status: "error" },
          { seq: 4, turn: "t" },
        ),
      ]),
    );
    show(folded, true);
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    const refused = row("tool:a");
    expect(refused).toHaveTextContent("denied");
    fireEvent.click(within(refused).getByRole("button"));
    expect(refused).toHaveTextContent(
      "Denied by Claude Code: [Unwanted Actions]",
    );
  });

  it("shows what waits on the owner last, a trace where it came, then the after slot", () => {
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        mk(
          "permission.requested",
          {
            requestId: "r",
            tool: "Bash",
            kind: "command",
            command: "npm i",
            mode: "auto",
            canAlwaysAllow: false,
          },
          { seq: 2, turn: "t" },
        ),
        mk("assistant.text", { blockId: "b", text: "Later." }, { seq: 3 }),
        mk("session.status", { status: "approval" }, { seq: 4 }),
      ]),
    );
    const { container } = render(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        after={<p className="after">Waiting on you</p>}
      />,
    );
    expect(order(container).filter((k) => k !== "turn:t")).toEqual([
      "trace",
      "perm:r",
      "after",
    ]);
    expect(
      screen
        .getByText("Later.")
        .compareDocumentPosition(screen.getByTestId("perm:r")),
    ).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });
});

describe("Timeline of a long log", () => {
  // How many of these one-line rows jsdom's window takes at first (useTail).
  const TAIL = 29;
  afterEach(() => vi.restoreAllMocks());
  const T = "2026-12-15T06:00:00Z";
  const texts = (from: number, to: number) =>
    Array.from({ length: to - from }, (_, i) =>
      mk(
        "assistant.text",
        { blockId: `x${from + i}`, text: `Row ${from + i}` },
        { seq: from + i },
      ),
    );
  // The owner's word, a row like the texts; its time follows the full stop.
  const said = (seq: number) =>
    mk(
      "message.user",
      { messageId: `m${seq}`, text: `Row ${seq}.`, origin: "user" },
      { seq },
    );
  // Two sections: the plan's from seq 1, the units' from seq units.
  const course = (units: number, seq: number) =>
    mk(
      "course.updated",
      {
        steps: [
          { id: "plan", state: "done", round: 1 },
          { id: "units", state: "running", round: 1 },
        ],
        spans: [
          { step: "plan", seq: 1, at: T, end: T },
          { step: "units", seq: units, at: T },
        ],
      } as never,
      { seq },
    );
  const view = (folded: Folded, preview?: Folded) => (
    <Timeline
      sessionId="s1"
      folded={folded}
      working={false}
      preview={preview}
    />
  );
  const scrollerOf = (container: HTMLElement) =>
    container.querySelector(".timeline") as HTMLElement;
  const logOf = (container: HTMLElement) =>
    container.querySelector(".tl") as HTMLElement;
  const filled = (container: HTMLElement) =>
    waitFor(() => expect(logOf(container)).not.toHaveAttribute("aria-busy"));
  // The rendered rows in order: a text by its number, a marker, a message.
  const rowsIn = (container: HTMLElement) =>
    [...(container.querySelector(".tl")?.children ?? [])].map((el) =>
      el.matches(".mk") || el.querySelector(".mk")
        ? "marker"
        : (/Row \d+/.exec(el.textContent ?? "")?.[0] ?? "other"),
    );
  const names = (from: number, to: number) =>
    Array.from({ length: to - from }, (_, i) => `Row ${from + i}`);
  // jsdom has no layout: the scroller's sizes are set by hand.
  function layout(
    el: HTMLElement,
    height: { scroll: number; hidden?: boolean },
  ) {
    let top = 0;
    Object.defineProperty(el, "clientHeight", {
      get: () => (height.hidden ? 0 : 500),
    });
    Object.defineProperty(el, "scrollHeight", { get: () => height.scroll });
    Object.defineProperty(el, "scrollTop", {
      get: () => top,
      set: (v: number) => {
        top = Math.max(0, Math.min(v, height.scroll - 500));
      },
    });
  }
  const scrollUp = (el: HTMLElement, top: number) => {
    fireEvent.wheel(el, { deltaY: -120 });
    el.scrollTop = top;
    fireEvent.scroll(el);
  };

  it("has every waiting card in the first commit", async () => {
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        mk(
          "question.asked",
          {
            requestId: "q",
            questions: [
              { id: "a", text: "Which?", multiSelect: false, options: [] },
            ],
          },
          { seq: 2, turn: "t" },
        ),
        mk(
          "plan.proposed",
          { requestId: "p", plan: "The plan" },
          { seq: 3, turn: "t" },
        ),
        mk(
          "permission.requested",
          {
            requestId: "r",
            tool: "Bash",
            kind: "command",
            command: "npm i",
            mode: "auto",
            canAlwaysAllow: false,
          },
          { seq: 4, turn: "t" },
        ),
        ...texts(5, 105),
        mk("session.status", { status: "approval" }, { seq: 200 }),
      ]),
    );
    const { container } = render(view(folded));
    // The place each came at is not rendered yet, the card is.
    expect(container.querySelectorAll(".trace")).toHaveLength(0);
    expect(screen.queryByText("Row 74")).toBeNull();
    for (const key of ["question:q", "plan:p", "perm:r"])
      expect(row(key)).toBeInTheDocument();
    await filled(container);
    expect(container.querySelectorAll(".trace")).toHaveLength(3);
    expect(screen.getByText("Row 5")).toBeInTheDocument();
  });

  it("cuts inside an open section, then shows both sections whole", async () => {
    const { container } = render(
      view(
        foldEvents(
          stateOf([
            ...texts(1, 45),
            said(45),
            ...texts(46, 61),
            course(51, 99),
          ]),
        ),
      ),
    );
    const all = ["marker", ...names(1, 51), "marker", ...names(51, 61)];
    expect(rowsIn(container)).toEqual(all.slice(-TAIL));
    // Busy until the last row is in: nothing reads the history out.
    expect(logOf(container)).toHaveAttribute("aria-busy", "true");
    await filled(container);
    expect(rowsIn(container)).toEqual(all);
    for (const mark of container.querySelectorAll(".mk"))
      expect(mark).toHaveAttribute("aria-expanded", "true");
  });

  it("keeps a folded section folded above the cut", async () => {
    const { container } = render(
      view(
        foldEvents(
          stateOf([
            ...texts(1, 51),
            said(51),
            ...texts(52, 101),
            course(51, 199),
          ]),
        ),
      ),
    );
    expect(rowsIn(container)).toEqual(names(101 - TAIL, 101));
    await filled(container);
    expect(rowsIn(container)).toEqual(["marker", "marker", ...names(51, 101)]);
    const [plan, units] = container.querySelectorAll(".mk");
    expect(plan).toHaveAttribute("aria-expanded", "false");
    expect(units).toHaveAttribute("aria-expanded", "true");
  });

  it("folds sections while the fill runs: by a click, and the one cut", async () => {
    const events = [
      ...texts(1, 45),
      said(45),
      ...texts(46, 61),
      course(51, 99),
    ];
    const { container, rerender } = render(view(foldEvents(stateOf(events))));
    // A click in the log ends the following: the fill then needs layout.
    layout(scrollerOf(container), { scroll: 2400 });
    // The marker and the units' ten rows are part of the tail.
    const above = names(51 - (TAIL - 11), 51);
    expect(rowsIn(container)).toEqual([...above, "marker", ...names(51, 61)]);
    fireEvent.click(container.querySelector(".mk") as HTMLElement);
    expect(rowsIn(container)).toEqual([...above, "marker"]);
    // The owner speaks in the units' section: the plan's, cut, folds away.
    rerender(view(foldEvents(stateOf([...events, said(100)]))));
    expect(rowsIn(container)).toEqual(["marker"]);
    expect(logOf(container)).toHaveAttribute("aria-busy", "true");
    await filled(container);
    expect(rowsIn(container)).toEqual(["marker", "marker"]);
    const [plan, units] = container.querySelectorAll<HTMLElement>(".mk");
    fireEvent.click(plan);
    fireEvent.click(units);
    expect(rowsIn(container)).toEqual([
      "marker",
      ...names(1, 51),
      "marker",
      ...names(51, 61),
      "Row 100",
    ]);
  });

  it("names a call at work far up without rendering its group at once", async () => {
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m1" }, { seq: 1, turn: "t" }),
        mk(
          "tool.started",
          { toolId: "b", name: "Bash", kind: "bash", command: "make slow" },
          { seq: 2, turn: "t" },
        ),
        ...texts(3, 103),
      ]),
    );
    const { container } = render(
      <Timeline sessionId="s1" folded={folded} working />,
    );
    const working = container.querySelector(".tl > :last-child");
    expect(working).toHaveTextContent("make slow");
    expect(container.querySelectorAll(".fold")).toHaveLength(0);
    await filled(container);
    expect(container.querySelectorAll(".fold")).toHaveLength(1);
    expect(container.querySelector(".tl > :last-child")).toBe(working);
  });

  it("brings a call asked for far up into view", async () => {
    const original = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
      function (this: HTMLElement) {
        const rect = original.call(this);
        if (this.dataset.testid !== "tool:u1") return rect;
        const top = this.closest<HTMLElement>(".timeline")?.scrollTop ?? 0;
        return { ...rect, top: 700 - top } as DOMRect;
      },
    );
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m1" }, { seq: 1, turn: "t" }),
        mk(
          "tool.started",
          {
            toolId: "u1",
            name: "Agent",
            kind: "subagent",
            description: "Bern",
          },
          { seq: 2, turn: "t" },
        ),
        ...texts(3, 103),
        said(103),
        ...texts(104, 154),
        course(103, 199),
      ]),
    );
    const at = (ask?: Reveal) => (
      <RevealContext.Provider value={ask}>
        {view(folded)}
      </RevealContext.Provider>
    );
    const { container, rerender } = render(at());
    const el = scrollerOf(container);
    layout(el, { scroll: 2400 });
    // Still filling: the call's section is folded and not rendered.
    rerender(at({ toolId: "u1", n: 1 }));
    expect(logOf(container)).toHaveAttribute("aria-busy", "true");
    expect(screen.queryByTestId("tool:u1")).toBeNull();
    await waitFor(() => expect(el.scrollTop).toBe(660));
    expect(row("tool:u1")).toHaveClass("shown");
    await filled(container);
    expect(el.scrollTop).toBe(660);
  });

  it("does not follow for a scroll event that comes once a page hides it", async () => {
    const { container, rerender } = render(
      view(foldEvents(stateOf(texts(1, 101)))),
    );
    await filled(container);
    const el = scrollerOf(container);
    const height = { scroll: 2400, hidden: false };
    layout(el, height);
    rerender(view(foldEvents(stateOf(texts(1, 101)))));
    expect(el.scrollTop).toBe(1900);
    scrollUp(el, 600);
    height.hidden = true;
    height.scroll = 0;
    fireEvent.scroll(el);
    height.hidden = false;
    height.scroll = 2400;
    rerender(view(foldEvents(stateOf(texts(1, 102)))));
    expect(el.scrollTop).toBe(600);
  });

  describe("whose preview the whole log replaces", () => {
    // The preview is busy all along: its first row says it is whole.
    const wholePreview = (container: HTMLElement, first: string) =>
      waitFor(() => expect(rowsIn(container)[1]).toBe(first));
    const call = (id: string, seq: number) => [
      mk(
        "tool.started",
        { toolId: id, name: "Bash", kind: "bash", command: id },
        { seq, turn: "t" },
      ),
      mk(
        "tool.finished",
        { toolId: id, status: "ok" },
        { seq: seq + 1, turn: "t" },
      ),
    ];
    const end = texts(5000, 5050);
    const reading = foldEvents({
      ...emptyStream,
      replayTo: 5049,
      reading: true,
    });
    const preview = foldEvents({ ...stateOf(end), lastSeq: 5049 });
    const all = foldEvents({
      ...stateOf([...texts(1, 101), ...end]),
      caughtUp: true,
    });

    it("starts with what it showed for a view that follows", async () => {
      const { container, rerender } = render(view(reading, preview));
      expect(rowsIn(container).slice(1)).toEqual(names(5050 - TAIL, 5050));
      await wholePreview(container, "Row 5000");
      const el = scrollerOf(container);
      layout(el, { scroll: 2600 });
      rerender(view(all, preview));
      expect(rowsIn(container)).toEqual(names(5000, 5050));
      expect(el.scrollTop).toBe(2100);
      await filled(container);
      expect(rowsIn(container)).toEqual([
        ...names(1, 101),
        ...names(5000, 5050),
      ]);
    });

    it("keeps a group open the owner opened before following again", async () => {
      const page = [...call("b", 4998), ...end];
      const { container, rerender } = render(
        view(reading, foldEvents({ ...stateOf(page), lastSeq: 5049 })),
      );
      await wholePreview(container, "other");
      const el = scrollerOf(container);
      layout(el, { scroll: 2600 });
      const group = () => container.querySelector(".fold-btn") as HTMLElement;
      const opened = group();
      fireEvent.click(opened);
      expect(opened).toHaveAttribute("aria-expanded", "true");
      el.scrollTop = 2100;
      fireEvent.scroll(el);
      rerender(
        view(
          foldEvents({
            ...stateOf([...texts(1, 101), ...page]),
            caughtUp: true,
          }),
        ),
      );
      expect(el.scrollTop).toBe(2100);
      await filled(container);
      expect(screen.getByText("Row 1")).toBeInTheDocument();
      expect(group()).toBe(opened);
      expect(opened).toHaveAttribute("aria-expanded", "true");
    });

    it("keeps the place of an owner who scrolled up", async () => {
      const { container, rerender } = render(view(reading, preview));
      await wholePreview(container, "Row 5000");
      const el = scrollerOf(container);
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(reading, preview));
      expect(el.scrollTop).toBe(1500);
      scrollUp(el, 600);
      height.scroll = 2600;
      rerender(view(all, preview));
      // All the preview showed, at the same distance from the end; the rest
      // is still to come.
      expect(rowsIn(container)).toEqual(names(5000, 5050));
      expect(el.scrollTop).toBe(1200);
      expect(logOf(container)).toHaveAttribute("aria-busy", "true");
      await filled(container);
      expect(rowsIn(container)).toHaveLength(150);
    });

    it("keeps it in a group the preview's page began inside", async () => {
      const turn = mk(
        "turn.started",
        { messageId: "m" },
        { seq: 4990, turn: "t" },
      );
      const page = [...call("b", 4998), ...end];
      const cut = foldEvents({ ...stateOf(page), lastSeq: 5049 });
      const { container, rerender } = render(view(reading, cut));
      await wholePreview(container, "other");
      expect(container.querySelectorAll(".fold")).toHaveLength(1);
      const el = scrollerOf(container);
      layout(el, { scroll: 2000 });
      rerender(view(reading, cut));
      scrollUp(el, 600);
      rerender(
        view(
          foldEvents({
            ...stateOf([...texts(1, 101), turn, ...call("a", 4995), ...page]),
            caughtUp: true,
          }),
        ),
      );
      expect(container.querySelectorAll(".fold")).toHaveLength(1);
      expect(screen.queryByText("Row 100")).toBeNull();
      await filled(container);
      expect(screen.getByText("Row 1")).toBeInTheDocument();
    });
  });
});

describe("Timeline scrollbar press", () => {
  it("drops its window listeners on unmount and on a next press", () => {
    const add = vi.spyOn(window, "addEventListener");
    const remove = vi.spyOn(window, "removeEventListener");
    const view = show(
      foldEvents(
        stateOf([
          mk(
            "message.user",
            { messageId: "m1", text: "Hi", origin: "user" },
            { seq: 1 },
          ),
        ]),
      ),
    );
    const scroller = view.container.querySelector(".timeline") as HTMLElement;
    const ups = () =>
      add.mock.calls
        .filter(([type]) => type === "pointerup")
        .map(([, fn]) => fn);
    const removed = (fn: unknown) =>
      remove.mock.calls.some(([type, f]) => type === "pointerup" && f === fn);
    fireEvent.pointerDown(scroller);
    fireEvent.pointerDown(scroller);
    const [first, second] = ups();
    expect(removed(first)).toBe(true);
    expect(removed(second)).toBe(false);
    view.unmount();
    expect(removed(second)).toBe(true);
    add.mockRestore();
    remove.mockRestore();
  });
});
