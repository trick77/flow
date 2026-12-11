import { readFileSync } from "node:fs";
import { join } from "node:path";

import { useState, type ReactNode } from "react";

import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";

import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { fixtureEvents, fixtureLines, mk } from "../test/flowEvents";
import { THOUGHT_CAP_PX } from "./Activity";
import { foldEvents, type Folded, withPreviews } from "./fold";
import { ListedSession } from "./SessionLink";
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

  it("shows the owner's running command without its stop", () => {
    const shell = foldEvents(
      stateOf([
        {
          ...mk(
            "tool.started",
            {
              toolId: "sh",
              name: "Bash",
              kind: "bash",
              command: "npm test",
              origin: "user",
            },
            { seq: 1 },
          ),
          cmd: "run-1",
        },
      ]),
    );
    const { rerender } = render(
      <Timeline sessionId="s1" folded={shell} working={false} />,
    );
    const stop = () => screen.queryByRole("button", { name: "Stop npm test" });
    expect(stop()).toBeInTheDocument();
    rerender(
      <Timeline sessionId="s1" folded={shell} working={false} readOnly />,
    );
    expect(screen.getByText("npm test")).toBeInTheDocument();
    expect(stop()).toBeNull();
  });

  it("shows what comes after the items inside the followed log, also without any", () => {
    render(
      <Timeline
        sessionId="s1"
        folded={foldEvents(emptyStream)}
        working={false}
        after={<p>After</p>}
      />,
    );
    expect(screen.getByRole("log")).toContainElement(screen.getByText("After"));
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

  it("notes a turn the agent began by itself above its group", () => {
    const read = (id: string, seq: number, turn: string) =>
      mk(
        "tool.started",
        { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
        { seq, turn },
      );
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "u" }),
          read("u1", 2, "u"),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 10 },
            {
              seq: 3,
              turn: "u",
            },
          ),
          mk("turn.started", { origin: "provider" }, { seq: 4, turn: "p" }),
          read("p1", 5, "p"),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 20 },
            {
              seq: 6,
              turn: "p",
            },
          ),
        ]),
      ),
    );
    expect(screen.getAllByText(en.timeline.selfStarted)).toHaveLength(1);
    const own = row("turn:p");
    const note = within(own).getByText(en.timeline.selfStarted);
    expect(note).toBe(own.firstElementChild);
    expect(
      note.compareDocumentPosition(within(own).getByRole("button")) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      within(row("turn:u")).queryByText(en.timeline.selfStarted),
    ).toBeNull();
  });

  it("notes a turn of text only above its text", () => {
    const started = mk(
      "turn.started",
      { origin: "provider" },
      { seq: 1, turn: "p" },
    );
    const text = mk(
      "assistant.text",
      { blockId: "pa", text: "Done by myself" },
      { seq: 2, turn: "p" },
    );
    const above = () => {
      const note = screen.getByText(en.timeline.selfStarted);
      expect(
        note.compareDocumentPosition(screen.getByText("Done by myself")) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    };
    // While it runs the note stands alone above the text, the clock below.
    const { unmount } = show(foldEvents(stateOf([started, text])));
    above();
    expect(within(row("turn:p")).queryByRole("button")).toBeNull();
    unmount();
    show(
      foldEvents(
        stateOf([
          started,
          text,
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 20 },
            { seq: 3, turn: "p" },
          ),
        ]),
      ),
    );
    above();
    expect(screen.getAllByText(en.timeline.selfStarted)).toHaveLength(1);
  });

  it("opens a command row to the whole command, wrapped", () => {
    const command = `go test -race -count=50 -run 'TestMigrations' ./${"pkg/".repeat(40)}...`;
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          mk(
            "tool.started",
            { toolId: "b1", name: "Bash", kind: "bash", command },
            { seq: 2, turn: "t" },
          ),
        ]),
      ),
      true,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    const r = row("tool:b1");
    const toggle = within(r).getByRole("button", { name: /^Running/ });
    expect(r.querySelector("pre")).toBeNull();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const pre = r.querySelector("pre") as HTMLElement;
    expect(pre).toHaveClass("cmd-wrap");
    expect(pre.textContent).toBe(command);
  });

  it("shows a thought row's whole thinking inline, not counted as a step", () => {
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          mk(
            "tool.started",
            { toolId: "a", name: "Read", kind: "read", path: "a.go" },
            { seq: 2, turn: "t" },
          ),
          mk(
            "tool.finished",
            { toolId: "a", status: "ok" },
            { seq: 3, turn: "t" },
          ),
          mk(
            "assistant.thinking",
            {
              blockId: "b",
              text: "**Finding the `store`**\n\nIt sits in db.go.",
            },
            { seq: 4, turn: "t" },
          ),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 2000 },
            { seq: 5, turn: "t" },
          ),
        ]),
      ),
    );
    fireEvent.click(
      screen.getByRole("button", { name: line("Worked for 2s", "1 step") }),
    );
    const r = row("thought:b");
    // The whole thinking sits on the row: no label, no toggle.
    expect(within(r).queryByRole("button")).toBeNull();
    expect(r).not.toHaveTextContent(/Thought/);
    const body = r.querySelector(".answer.thought") as HTMLElement;
    expect(body).not.toHaveClass("thought-clamp");
    expect(within(body).getByText("store").tagName).toBe("CODE");
    expect(body).toHaveTextContent("Finding the store");
    expect(within(body).getByText(/It sits in db\.go\./)).toBeVisible();
  });

  describe("a thought's height", () => {
    afterEach(() => {
      vi.restoreAllMocks();
    });

    // showThought renders a turn with one thought of the given height, its
    // group open, and returns the thought's row.
    function showThought(height: number, truncated?: boolean): HTMLElement {
      vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(
        height,
      );
      show(
        foldEvents(
          stateOf([
            mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
            mk(
              "tool.started",
              { toolId: "a", name: "Read", kind: "read", path: "a.go" },
              { seq: 2, turn: "t" },
            ),
            mk(
              "tool.finished",
              { toolId: "a", status: "ok" },
              { seq: 3, turn: "t" },
            ),
            mk(
              "assistant.thinking",
              {
                blockId: "b",
                text: "Head\n…\ntail",
                ...(truncated && { truncated }),
              },
              { seq: 4, turn: "t" },
            ),
            mk(
              "turn.ended",
              { outcome: "completed", durationMs: 2000 },
              { seq: 5, turn: "t" },
            ),
          ]),
        ),
      );
      fireEvent.click(
        screen.getByRole("button", { name: line("Worked for 2s", "1 step") }),
      );
      return row("thought:b");
    }

    it("is clamped over the cap until Show more", () => {
      const r = showThought(117);
      const body = r.querySelector(".answer.thought") as HTMLElement;
      const button = within(r).getByRole("button", {
        name: en.timeline.thoughtMore,
      });
      expect(body).toHaveClass("thought-clamp");
      expect(button).toHaveAttribute("aria-expanded", "false");
      fireEvent.click(button);
      expect(body).not.toHaveClass("thought-clamp");
      expect(button).toHaveTextContent(en.timeline.thoughtLess);
      expect(button).toHaveAttribute("aria-expanded", "true");
      expect(r).not.toHaveTextContent(en.timeline.thoughtTruncated);
      fireEvent.click(button);
      expect(body).toHaveClass("thought-clamp");
      expect(button).toHaveTextContent(en.timeline.thoughtMore);
    });

    it("is left alone up to a line over the cap", () => {
      const r = showThought(110);
      expect(r.querySelector(".thought-clamp")).toBeNull();
      expect(within(r).queryByRole("button")).toBeNull();
    });

    it("shows a cut thought's note only when not clamped", () => {
      const r = showThought(117, true);
      const note = en.timeline.thoughtTruncated;
      expect(within(r).queryByText(note)).toBeNull();
      fireEvent.click(within(r).getByRole("button"));
      expect(within(r).getByText(note)).toHaveClass("thought-note");
    });

    it("shows a cut thought's note when it fits", () => {
      const r = showThought(THOUGHT_CAP_PX, true);
      expect(within(r).getByText(en.timeline.thoughtTruncated)).toBeVisible();
    });

    it("has the same cap in the CSS", () => {
      const css = readFileSync(join(__dirname, "..", "index.css"), "utf8");
      const px = /\.thought-clamp\s*\{[^}]*max-height:\s*([\d.]+)px/.exec(css);
      expect(Number(px?.[1])).toBe(THOUGHT_CAP_PX);
    });

    describe("with a ResizeObserver", () => {
      // The observers of a thought's element; the timeline has its own.
      let observers: FakeObserver[] = [];
      class FakeObserver {
        target?: Element;
        disconnected = false;
        readonly fire: () => void;
        constructor(fire: () => void) {
          this.fire = fire;
        }
        observe(el: Element) {
          this.target = el;
          if (el.matches(".answer.thought")) observers.push(this);
        }
        unobserve() {}
        disconnect() {
          this.disconnected = true;
        }
      }

      // resize gives the thought a new height and tells its live observer.
      function resize(height: number) {
        vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(
          height,
        );
        const live = observers.filter((o) => !o.disconnected);
        expect(live).toHaveLength(1);
        act(() => live[0].fire());
      }

      beforeEach(() => {
        observers = [];
        vi.stubGlobal("ResizeObserver", FakeObserver);
      });
      afterEach(() => {
        vi.unstubAllGlobals();
      });

      it("is clamped once it grows over the cap", () => {
        const r = showThought(THOUGHT_CAP_PX);
        const body = r.querySelector(".answer.thought");
        expect(body).not.toHaveClass("thought-clamp");
        resize(117);
        expect(body).toHaveClass("thought-clamp");
        expect(
          within(r).getByRole("button", { name: en.timeline.thoughtMore }),
        ).toBeVisible();
      });

      it("is no longer clamped once it fits", () => {
        const r = showThought(117);
        const body = r.querySelector(".answer.thought");
        expect(body).toHaveClass("thought-clamp");
        resize(THOUGHT_CAP_PX);
        expect(body).not.toHaveClass("thought-clamp");
        expect(within(r).queryByRole("button")).toBeNull();
      });

      it("is measured once shown, and keeps its clamp while hidden", () => {
        const r = showThought(0);
        const body = r.querySelector(".answer.thought");
        expect(body).not.toHaveClass("thought-clamp");
        resize(117);
        expect(body).toHaveClass("thought-clamp");
        resize(0);
        expect(body).toHaveClass("thought-clamp");
      });

      it("is observed no more after it unmounts", () => {
        showThought(THOUGHT_CAP_PX);
        expect(observers.some((o) => !o.disconnected)).toBe(true);
        cleanup();
        expect(observers.every((o) => o.disconnected)).toBe(true);
      });
    });
  });

  it("shows thinking messages as one Thinking indicator after the clock, not as rows", () => {
    const pt = (raw: unknown, seq: number) =>
      mk(
        "provider.passthrough",
        { provider: "claude", name: "system/thinking_tokens", raw },
        { seq, turn: "t" },
      );
    const { container } = show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          pt({ estimated_tokens: 40 }, 2),
          pt({ estimated_tokens: 1834 }, 3),
        ]),
      ),
      true,
    );
    expect(container.querySelector(".working")).toHaveTextContent(
      /^Working for [^·]+ · Thinking…$/,
    );
    expect(screen.queryByText(en.timeline.passthrough)).toBeNull();
    // No step yet: no group, the indicator alone.
    expect(screen.queryByRole("button", { name: /^Working for / })).toBeNull();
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

  it("shows no counts for an edit without lines, and still says it failed", () => {
    const t = "x";
    const events = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      mk(
        "tool.started",
        { toolId: "a", name: "Edit", kind: "edit", path: "a.png" },
        { seq: 2, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "a", status: "error", result: { added: 0, removed: 0 } },
        { seq: 3, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "b", name: "Edit", kind: "edit", path: "b.png" },
        { seq: 4, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "b", status: "ok", result: { added: 0, removed: 0 } },
        { seq: 5, turn: t },
      ),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 1000 },
        { seq: 6, turn: t },
      ),
    ];
    show(foldEvents(stateOf(events)));
    fireEvent.click(screen.getByRole("button", { name: /Worked for/ }));
    const failed = row("tool:a").querySelector(".tsrc.bad");
    expect(failed).toHaveTextContent(en.timeline.toolFailed);
    expect(row("tool:a")).not.toHaveTextContent(/\+0|−0/);
    expect(row("tool:b")).toHaveTextContent("b.png");
    expect(row("tool:b")).not.toHaveTextContent(/\+0|−0/);
    expect(row("tool:b").querySelector(".tsrc")).toBeNull();
  });

  it("names Flow's own tools by what they do, in either provider's form", () => {
    const t = "x";
    const { container } = show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
          mk(
            "tool.started",
            {
              toolId: "a",
              name: "mcp__flow__create_session",
              kind: "mcp",
              input: { title: "Fix login", prompt: "..." },
            },
            { seq: 2, turn: t },
          ),
          mk(
            "tool.finished",
            { toolId: "a", status: "ok" },
            { seq: 3, turn: t },
          ),
          mk(
            "tool.started",
            { toolId: "b", name: "flow_list_sessions", kind: "other" },
            { seq: 4, turn: t },
          ),
          mk(
            "tool.finished",
            { toolId: "b", status: "ok" },
            { seq: 5, turn: t },
          ),
          mk(
            "tool.started",
            {
              toolId: "d",
              name: "mcp__flow__create_session",
              kind: "mcp",
              input: { title: "Never made" },
            },
            { seq: 6, turn: t },
          ),
          mk(
            "tool.finished",
            { toolId: "d", status: "denied" },
            { seq: 7, turn: t },
          ),
          mk(
            "tool.started",
            {
              toolId: "c",
              name: "mcp__flow__wait_for_sessions",
              kind: "mcp",
              input: { sessions: ["s1"] },
            },
            { seq: 8, turn: t },
          ),
        ]),
      ),
      true,
    );
    const fold = screen.getByRole("button", { name: /^Working for / });
    expect(fold).toHaveTextContent(
      /^Working for [^·]+ · Waiting for sessions s1$/,
    );
    fireEvent.click(fold);
    expect(row("tool:a")).toHaveTextContent(/^Started a session Fix login$/);
    expect(row("tool:b").querySelector(".ttext")?.textContent).toBe(
      "Listed sessions",
    );
    expect(row("tool:c")).toHaveTextContent(/^Waiting for sessions/);
    // A denied call claims nothing: the kind's verb and the tool's name.
    expect(row("tool:d")).toHaveTextContent(/^Called Start sessiondenied$/);
    expect(container.textContent).not.toContain("mcp__flow__");
  });

  it("names the sessions a Flow call is about, and while it waits their status", () => {
    const t = "x";
    const child = "01a2662b-deea-72d7-a22a-8d6b791349e1";
    const folded = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
        mk(
          "tool.started",
          {
            toolId: "a",
            name: "mcp__flow__send_message",
            kind: "mcp",
            input: { session: child, text: "next unit" },
          },
          { seq: 2, turn: t },
        ),
        mk("tool.finished", { toolId: "a", status: "ok" }, { seq: 3, turn: t }),
        mk(
          "tool.started",
          {
            toolId: "b",
            name: "mcp__flow__wait_for_sessions",
            kind: "mcp",
            input: { sessions: [child, "gone"] },
          },
          { seq: 4, turn: t },
        ),
        // OpenCode's form: kind other with an input, so the head opens the row.
        mk(
          "tool.started",
          {
            toolId: "c",
            name: "flow_send_message",
            kind: "other",
            input: { session: child, text: "next unit" },
          },
          { seq: 5, turn: t },
        ),
        mk("tool.finished", { toolId: "c", status: "ok" }, { seq: 6, turn: t }),
      ]),
    );
    render(
      <ListedSession.Provider
        value={(id) =>
          id === child
            ? { title: "Implement canton AR", status: "working" }
            : undefined
        }
      >
        <Timeline sessionId="s1" folded={folded} working />
      </ListedSession.Provider>,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    expect(row("tool:a")).toHaveTextContent(
      /^Messaged a session Implement canton AR$/,
    );
    expect(row("tool:b").querySelector(".ttext")?.textContent).toMatch(
      line("Waiting for sessions Implement canton AR", "Working, gone"),
    );
    expect(
      within(row("tool:b")).getByRole("link", { name: "Implement canton AR" }),
    ).toBeInTheDocument();
    // Inside the row's toggle button the title is plain text.
    expect(row("tool:c")).toHaveTextContent(
      /^Messaged a session Implement canton AR/,
    );
    expect(within(row("tool:c")).queryByRole("link")).toBeNull();
  });

  it("summarizes tool results and outcomes", () => {
    const t = "x";
    const events = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      mk(
        "tool.started",
        { toolId: "a", name: "Bash", kind: "bash", command: "false" },
        { seq: 2, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "a", status: "error", result: { exitCode: 2 } },
        { seq: 3, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "b", name: "Bash", kind: "bash", description: "tests" },
        { seq: 4, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "b", status: "ok", result: { testsPassed: 24 } },
        { seq: 5, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "c", name: "Read", kind: "read", path: "a.go" },
        { seq: 6, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "c", status: "denied" },
        { seq: 7, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "d", name: "WebFetch", kind: "web", url: "https://x.test" },
        { seq: 8, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "d", status: "interrupted" },
        { seq: 9, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "e", name: "mcp__gh__pr", kind: "mcp" },
        { seq: 10, turn: t },
      ),
      mk(
        "tool.finished",
        {
          toolId: "e",
          status: "ok",
          result: { pullRequest: { repo: "o/r", number: 212 } },
        },
        { seq: 11, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "f", name: "Teleport", kind: "teleport" as "other" },
        { seq: 12, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "f", status: "error" },
        { seq: 13, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "g", name: "TodoWrite", kind: "todo" },
        { seq: 14, turn: t },
      ),
      mk("tool.finished", { toolId: "g", status: "ok" }, { seq: 15, turn: t }),
      mk(
        "tool.started",
        { toolId: "h", name: "Glob", kind: "search", path: "src" },
        { seq: 16, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "h", status: "ok", result: { matches: 1 } },
        { seq: 17, turn: t },
      ),
      mk(
        "tool.started",
        { toolId: "i", name: "Edit", kind: "edit", path: "b.go" },
        { seq: 18, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "i", status: "error", result: { testsPassed: 3 } },
        { seq: 19, turn: t },
      ),
      mk(
        "turn.ended",
        { outcome: "interrupted", durationMs: 3_725_000 },
        { seq: 21, turn: t },
      ),
      mk("notice", { code: "brand_new", level: "warning" }, { seq: 24 }),
      mk(
        "message.user",
        { messageId: "p", text: "From above", origin: "parent_session" },
        { seq: 25 },
      ),
    ];
    show(foldEvents(stateOf(events)));
    const fold = screen.getByRole("button", {
      name: line("Worked for 1h 02m", "interrupted", "9 steps", "2 failed"),
    });
    fireEvent.click(fold);
    // A command that ran and exited non-zero is no failure: its code shows
    // faintly once the row is opened.
    expect(row("tool:a")).toHaveTextContent(/^Ran false$/);
    expect(row("tool:a").querySelector(".tsrc")).toBeNull();
    fireEvent.click(within(row("tool:a")).getByRole("button"));
    const exit = within(row("tool:a")).getByText("exit 2");
    expect(exit).toHaveClass("tsrc");
    expect(exit).not.toHaveClass("bad");
    expect(row("tool:b")).toHaveTextContent("Ran tests24 passed");
    expect(row("tool:b").querySelector(".tsrc.ok")).not.toBeNull();
    expect(row("tool:c")).toHaveTextContent("Read a.godenied");
    expect(row("tool:d")).toHaveTextContent(
      "Fetched https://x.testinterrupted",
    );
    expect(row("tool:e")).toHaveTextContent("Called pr (gh)pull request #212");
    expect(row("tool:f")).toHaveTextContent("Used Teleportfailed");
    expect(row("tool:g")).toHaveTextContent(/^Updated the todo list$/);
    // No target: no space after the verb, and the verb keeps its margin.
    const todoText = row("tool:g").querySelector(".ttext");
    expect(todoText?.textContent).toBe("Updated the todo list");
    expect(row("tool:g").querySelector(".verb")).not.toHaveClass("spaced");
    expect(row("tool:h").querySelector(".verb")).toHaveClass("spaced");
    expect(row("tool:h")).toHaveTextContent("Searched for src1 result");
    expect(row("tool:i").querySelector(".tsrc.bad")).toHaveTextContent(
      "3 passed",
    );
    expect(screen.getByText("Notice: brand_new")).toBeInTheDocument();
    expect(screen.getByText(en.timeline.fromParent)).toBeInTheDocument();
  });

  it("counts a command's non-zero exit as no failure, a failed call as one", () => {
    const t = "x";
    const bash = (toolId: string, seq: number) =>
      mk(
        "tool.started",
        { toolId, name: "Bash", kind: "bash", command: `test -f ${toolId}` },
        { seq, turn: t },
      );
    const events = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      // OpenCode: the code alone.
      bash("oc", 2),
      mk(
        "tool.finished",
        { toolId: "oc", status: "error", result: { exitCode: 3 } },
        { seq: 3, turn: t },
      ),
      // Claude: the code and the output that carries it.
      bash("cc", 4),
      mk(
        "tool.finished",
        {
          toolId: "cc",
          status: "error",
          output: "Exit code 1",
          result: { exitCode: 1 },
        },
        { seq: 5, turn: t },
      ),
      bash("to", 6),
      mk(
        "tool.finished",
        { toolId: "to", status: "error", output: "Command timed out" },
        { seq: 7, turn: t },
      ),
      // OpenCode without the command: the code still opens the row.
      mk(
        "tool.started",
        { toolId: "nc", name: "bash", kind: "bash" },
        { seq: 8, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "nc", status: "error", result: { exitCode: 2 } },
        { seq: 9, turn: t },
      ),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5000 },
        { seq: 10, turn: t },
      ),
    ];
    show(foldEvents(stateOf(events)));
    fireEvent.click(
      screen.getByRole("button", {
        name: line("Worked for 5s", "4 steps", "1 failed"),
      }),
    );
    fireEvent.click(within(row("tool:nc")).getByRole("button"));
    const ncExit = within(row("tool:nc")).getByText("exit 2");
    expect(ncExit).toHaveClass("tsrc");
    expect(ncExit).not.toHaveClass("bad");
    for (const key of ["tool:oc", "tool:cc", "tool:nc"]) {
      expect(row(key)).not.toHaveTextContent("failed");
      expect(row(key).querySelector(".bad")).toBeNull();
    }
    expect(row("tool:to").querySelector(".tsrc.bad")).toHaveTextContent(
      "failed",
    );
    fireEvent.click(within(row("tool:oc")).getByRole("button"));
    expect(within(row("tool:oc")).getByText("exit 3")).not.toHaveClass("bad");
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

  it("disables the toggle of a fold without rows", () => {
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 41000 },
            { seq: 2, turn: "t" },
          ),
        ]),
      ),
    );
    expect(
      screen.getByRole("button", { name: "Worked for 41s" }),
    ).toBeDisabled();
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

  it("shows a running subagent's latest step and tool uses", () => {
    const at = (seq: number, parent?: string) => ({
      seq,
      turn: "t",
      ...(parent && { parentTool: parent }),
    });
    const agent = (extra: TypedEvent[]) =>
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, at(1)),
          mk(
            "tool.started",
            {
              toolId: "ag",
              name: "Agent",
              kind: "subagent",
              description: "review",
            },
            at(2),
          ),
          mk(
            "task.started",
            { taskId: "k", kind: "agent", background: false, output: false },
            at(3, "ag"),
          ),
          ...extra,
        ]),
      );
    // Nothing under it yet: its name alone, as before.
    const { rerender } = show(agent([]), true);
    expect(head()).toHaveTextContent(/^Working for [^·]+ · Subagent review$/);
    // Between its calls: the latest one it made and how many.
    const between = [
      mk(
        "tool.started",
        { toolId: "e1", name: "Edit", kind: "edit", path: "a.go" },
        at(4, "ag"),
      ),
      mk("tool.finished", { toolId: "e1", status: "ok" }, at(5, "ag")),
      mk("task.updated", { taskId: "k", usage: { toolUses: 54 } }, at(6, "ag")),
    ];
    rerender(<Timeline sessionId="s1" folded={agent(between)} working />);
    expect(head()).toHaveTextContent(
      /^Working for [^·]+ · Subagent review › Edited a\.go · 54 tool uses$/,
    );
    // A call of its own runs: that call, still under the subagent's name.
    rerender(
      <Timeline
        sessionId="s1"
        folded={agent([
          ...between,
          mk(
            "tool.started",
            { toolId: "b1", name: "Bash", kind: "bash", command: "go test" },
            at(7, "ag"),
          ),
        ])}
        working
      />,
    );
    expect(head()).toHaveTextContent(
      /^Working for [^·]+ · Subagent review › Running go test · 54 tool uses$/,
    );
  });

  it("says a held shell call waits for free capacity, until it starts or ends", () => {
    const held = (extra: TypedEvent[]) =>
      running(3, [
        mk(
          "gate.queued",
          { position: 2, toolId: "s3" },
          { seq: 20, turn: "t" },
        ),
        ...extra,
      ]);
    const { rerender } = show(held([]), true);
    expect(head()).toHaveTextContent(
      / · Waiting for free capacity \(place 2\) step 3$/,
    );
    fireEvent.click(head());
    expect(row("tool:s3")).toHaveTextContent(
      /^Waiting for free capacity \(place 2\) step 3$/,
    );
    // It waits: no spinner, the clock icon.
    expect(row("tool:s3").querySelector(".spin")).toBeNull();
    // A later place replaces the first; a hold logged before its call's
    // row shows once the row comes.
    rerender(
      <Timeline
        sessionId="s1"
        folded={held([
          mk(
            "gate.queued",
            { position: 1, toolId: "s3" },
            { seq: 21, turn: "t" },
          ),
          mk(
            "gate.queued",
            { position: 2, toolId: "s9" },
            { seq: 22, turn: "t" },
          ),
          mk(
            "tool.started",
            { toolId: "s9", name: "Bash", kind: "bash", command: "step 9" },
            { seq: 23, turn: "t" },
          ),
        ])}
        working
      />,
    );
    expect(row("tool:s3")).toHaveTextContent(
      /^Waiting for free capacity \(place 1\) step 3$/,
    );
    expect(row("tool:s9")).toHaveTextContent(
      /^Waiting for free capacity \(place 2\) step 9$/,
    );
    expect(screen.queryByTestId("gate:22")).toBeNull();
    rerender(
      <Timeline
        sessionId="s1"
        folded={held([
          mk(
            "gate.started",
            { toolId: "s3", waitedMs: 5000 },
            { seq: 21, turn: "t" },
          ),
        ])}
        working
      />,
    );
    expect(row("tool:s3")).toHaveTextContent(/^Running step 3/);
    expect(row("tool:s3").querySelector(".spin")).not.toBeNull();
    rerender(
      <Timeline
        sessionId="s1"
        folded={held([
          mk(
            "tool.finished",
            { toolId: "s3", status: "interrupted" },
            { seq: 21, turn: "t" },
          ),
        ])}
        working
      />,
    );
    expect(row("tool:s3")).not.toHaveTextContent(/Waiting/);
  });

  it("splits at the agent's text: the text stays above new steps", () => {
    const { container } = show(running(7), true);
    const order = [...container.querySelectorAll(".tl > *")].map((el) =>
      el.classList.contains("fold") ? el.getAttribute("data-testid") : "text",
    );
    expect(order).toEqual(["text", "turn:t", "text", "turn:t:2"]);
    // The earlier group has its size, the latest the clock and the step.
    expect(screen.getByRole("button", { name: line("5 steps") })).toBeVisible();
    expect(head()).toHaveTextContent(/ · Running step 7$/);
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

  it("stays folded once the turn ended, with its size", () => {
    const ended = running(3, [
      mk(
        "tool.finished",
        { toolId: "s3", status: "ok" },
        { seq: 90, turn: "t" },
      ),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 75000 },
        { seq: 91, turn: "t" },
      ),
    ]);
    show(ended);
    const fold = screen.getByRole("button", {
      name: line("Worked for 1m 15s", "3 steps"),
    });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold.querySelector(".spin")).toBeNull();
  });

  it("shows thinking on the line while it is the latest activity", () => {
    show(
      running(2, [
        mk(
          "tool.finished",
          { toolId: "s2", status: "ok" },
          { seq: 90, turn: "t" },
        ),
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: "system/thinking_tokens",
            raw: { estimated_tokens: 300 },
          },
          { seq: 91, turn: "t" },
        ),
      ]),
      true,
    );
    expect(head()).toHaveTextContent(/ · Thinking…$/);
  });

  it("shows a secret request as its own card", () => {
    const req = {
      requestId: "sec",
      tool: "mcp__flow__request_secret",
      kind: "secret" as const,
      input: { name: "NPM_TOKEN", purpose: "Publish the package" },
      mode: "auto" as const,
      canAlwaysAllow: false,
    };
    show(running(1, [mk("permission.requested", req, { seq: 90, turn: "t" })]));
    const card = row("perm:sec");
    expect(card).toHaveClass("secret");
    expect(within(card).getByText("NPM_TOKEN")).toBeInTheDocument();
    expect(
      within(card).queryByRole("button", { name: en.timeline.allowOnce }),
    ).toBeNull();
  });

  it("keeps requests, plans, questions and errors outside the folded groups", () => {
    const req = {
      requestId: "r",
      tool: "Bash",
      kind: "command" as const,
      command: "rm -rf build",
      mode: "auto" as const,
      canAlwaysAllow: true,
    };
    show(
      running(3, [
        mk("permission.requested", req, { seq: 90, turn: "t" }),
        mk(
          "question.asked",
          {
            requestId: "q",
            questions: [
              {
                id: "a",
                text: "Which branch?",
                multiSelect: false,
                options: [{ id: "o", label: "main" }],
              },
            ],
          },
          { seq: 91, turn: "t" },
        ),
        mk(
          "plan.proposed",
          { requestId: "p", plan: "1. Ship" },
          {
            seq: 92,
            turn: "t",
          },
        ),
        mk(
          "notice",
          { code: "provider_error", level: "error", params: { error: "x" } },
          { seq: 93, turn: "t" },
        ),
        // Sent while the cards are open: no split yet.
        mk(
          "tool.started",
          { toolId: "early", name: "Read", kind: "read", path: "a.go" },
          { seq: 94, turn: "t" },
        ),
        mk(
          "tool.finished",
          { toolId: "early", status: "ok" },
          { seq: 95, turn: "t" },
        ),
        // The plan is decided, the question stays open.
        mk(
          "plan.resolved",
          { requestId: "p", decision: "approved" },
          { seq: 96, turn: "t" },
        ),
        mk(
          "tool.started",
          { toolId: "late", name: "Read", kind: "read", path: "b.go" },
          { seq: 97, turn: "t" },
        ),
      ]),
      true,
    );
    for (const key of ["perm:r", "question:q"]) {
      expect(row(key)).toBeVisible();
      expect(row(key).closest(".fold")).toBeNull();
    }
    // The decided plan shows as its one-line outcome.
    const decided = screen.getByText(en.timeline.planApproved);
    expect(decided).toBeVisible();
    expect(decided.closest(".fold")).toBeNull();
    const notice = screen.getByText(en.timeline.notices.provider_error);
    expect(notice.closest(".fold")).toBeNull();
    // A step while the cards are open joins the group above them; a resolved
    // plan splits, so the step after it opens a new group below the cards,
    // which carries the clock.
    const order = [...document.querySelectorAll(".tl > *")].map((el) =>
      el.classList.contains("answer")
        ? "text"
        : el.classList.contains("notice-error")
          ? "notice"
          : el.contains(decided)
            ? "plan:p"
            : el.getAttribute("data-testid"),
    );
    expect(order).toEqual([
      "text",
      "turn:t",
      "perm:r",
      "question:q",
      "plan:p",
      "notice",
      "turn:t:2",
    ]);
    // The earlier group keeps its steps, the one sent while the cards were
    // open included, its own running step and no clock.
    const earlier = screen.getByRole("button", {
      name: line("4 steps", "1 running"),
    });
    expect(earlier).toHaveAttribute("aria-expanded", "false");
    expect(row("turn:t")).toContainElement(earlier);
    fireEvent.click(earlier);
    expect(row("turn:t")).toContainElement(row("tool:early"));
    // The later group holds only the late step and is the live line itself.
    expect(row("turn:t:2")).toContainElement(head());
    expect(head()).toHaveTextContent(/^Working for [^·]+ · Reading b\.go$/);
    expect(
      screen.getAllByRole("button", { name: /^Working for / }),
    ).toHaveLength(1);
    expect(document.querySelector(".working")).toBeNull();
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

  it("marks a background call until its task ends", () => {
    const events = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      mk(
        "tool.started",
        { toolId: "bg", name: "Bash", kind: "bash", command: "make watch" },
        { seq: 2, turn: "t" },
      ),
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_started",
          raw: { task_id: "k", tool_use_id: "bg", is_backgrounded: true },
        },
        { seq: 3, turn: "t", parentTool: "bg" },
      ),
      mk(
        "tool.finished",
        { toolId: "bg", status: "ok" },
        { seq: 4, turn: "t" },
      ),
    ];
    const end = mk(
      "provider.passthrough",
      {
        provider: "claude",
        name: "system/task_notification",
        raw: { task_id: "k", tool_use_id: "bg", status: "completed" },
      },
      { seq: 5, turn: "t", parentTool: "bg" },
    );
    // An unknown message as the latest step: the line names it.
    const unknown = mk(
      "provider.passthrough",
      { provider: "claude", name: "system/brand_new", raw: {} },
      { seq: 6, turn: "t" },
    );
    const { rerender } = show(foldEvents(stateOf(events)), true);
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    expect(row("tool:bg")).toHaveTextContent(
      "Ran make watchrunning in background",
    );
    expect(row("tool:bg").querySelector(".spin")).not.toBeNull();
    rerender(
      <Timeline
        sessionId="s1"
        folded={foldEvents(stateOf([...events, end, unknown]))}
        working
      />,
    );
    expect(row("tool:bg")).toHaveTextContent("Ran make watchfinished");
    expect(row("tool:bg").querySelector(".spin")).toBeNull();
    expect(
      screen.getByRole("button", { name: /^Working for / }),
    ).toHaveTextContent(/Provider message system\/brand_new$/);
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

  // The owner's input, then a render before the scroll event it causes: the
  // render must not pull the view back down.
  it.each([
    ["a wheel up", (el: HTMLElement) => fireEvent.wheel(el, { deltaY: -120 })],
    [
      "a finger dragging down",
      (el: HTMLElement) => {
        fireEvent.touchStart(el, { touches: [{ clientY: 100 }] });
        fireEvent.touchMove(el, { touches: [{ clientY: 160 }] });
      },
    ],
    ["Page Up", (el: HTMLElement) => fireEvent.keyDown(el, { key: "PageUp" })],
    [
      "a press on the scrollbar",
      (el: HTMLElement) => fireEvent.pointerDown(el),
    ],
  ])("stops following on %s, before its scroll event", (_, input) => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    const at = (n: number) =>
      rerender(<Timeline sessionId="s1" folded={running(n)} working />);
    at(3);
    expect(el.scrollTop).toBe(1500);
    input(el);
    // The browser moved the view; its scroll event has not come yet.
    el.scrollTop = 1400;
    height.scroll = 2400;
    at(4);
    expect(el.scrollTop).toBe(1400);
    // At the bottom again: following.
    scrollTo(el, 1900);
    height.scroll = 2600;
    at(5);
    expect(el.scrollTop).toBe(2100);
  });

  it("keeps following on input that cannot scroll up", () => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    rerender(<Timeline sessionId="s1" folded={running(3)} working />);
    // Scrolling down, typing in a card's field: no reading up.
    fireEvent.wheel(el, { deltaY: 120 });
    fireEvent.keyDown(el, { key: "ArrowDown" });
    height.scroll = 2400;
    rerender(<Timeline sessionId="s1" folded={running(4)} working />);
    expect(el.scrollTop).toBe(1900);
    // A press on the scrollbar released at the bottom follows again.
    fireEvent.pointerDown(el);
    fireEvent.pointerUp(window);
    height.scroll = 2600;
    rerender(<Timeline sessionId="s1" folded={running(5)} working />);
    expect(el.scrollTop).toBe(2100);
  });

  it("follows again when the content shrinks the view onto the end", () => {
    const { container, rerender } = show(running(2), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000 };
    layout(el, height);
    rerender(<Timeline sessionId="s1" folded={running(3)} working />);
    expect(el.scrollTop).toBe(1500);
    fireEvent.wheel(el, { deltaY: -120 });
    scrollTo(el, 1200);
    // The content shrinks; the browser clamps to the new end and fires a
    // scroll, which counts as reaching the bottom.
    height.scroll = 1500;
    el.scrollTop = 1200;
    fireEvent.scroll(el);
    expect(el.scrollTop).toBe(1000);
    height.scroll = 2400;
    rerender(<Timeline sessionId="s1" folded={running(4)} working />);
    expect(el.scrollTop).toBe(1900);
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

  it("pins the composer inside the scroller, a wheel up over it reads up", () => {
    const composer = <textarea aria-label="Message" />;
    const { container, rerender } = render(
      <Timeline sessionId="s1" folded={running(2)} working dock={composer} />,
    );
    const el = container.querySelector(".timeline") as HTMLElement;
    const input = screen.getByRole("textbox", { name: "Message" });
    expect(input.parentElement).toHaveClass("dock");
    expect(input.parentElement?.parentElement).toBe(el);
    const height = { scroll: 2000 };
    layout(el, height);
    const at = (n: number) =>
      rerender(
        <Timeline sessionId="s1" folded={running(n)} working dock={composer} />,
      );
    at(3);
    expect(el.scrollTop).toBe(1500);
    // The wheel over the composer scrolls the timeline: reading up.
    fireEvent.wheel(input, { deltaY: -120 });
    el.scrollTop = 1400;
    height.scroll = 2400;
    at(4);
    expect(el.scrollTop).toBe(1400);
  });

  describe("with a ResizeObserver", () => {
    let resized: (() => void)[] = [];
    beforeEach(() => {
      resized = [];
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
    });
    afterEach(() => vi.unstubAllGlobals());
    const resize = () => act(() => resized.forEach((cb) => cb()));

    it("follows growth no render sees, resumes when a group closes at the bottom", () => {
      const { container, rerender } = show(running(2), true);
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      resize();
      expect(el.scrollTop).toBe(1500);
      // A row of its own grew (no render of the timeline).
      height.scroll = 2100;
      resize();
      expect(el.scrollTop).toBe(1600);

      // Open the running group: the view stays.
      const head = screen.getByRole("button", { name: /^Working for / });
      fireEvent.click(head);
      height.scroll = 2500;
      resize();
      expect(el.scrollTop).toBe(1600);
      // Closed again: back at the bottom without a scroll, following again.
      fireEvent.click(head);
      height.scroll = 2100;
      resize();
      height.scroll = 2300;
      rerender(<Timeline sessionId="s1" folded={running(3)} working />);
      expect(el.scrollTop).toBe(1800);
    });

    // A short session: the content fits, so every frame of a fold rolling
    // open is "at the bottom". Only a roll-down keeps the follow off.
    it.each([
      ["rolling down", "down", 0],
      ["rolling up", "up", 400],
      ["at rest", null, 400],
    ] as const)(
      "re-arms the follow at the bottom after an open only when not %s",
      (_, rolling, top) => {
        const { container } = show(running(2), true);
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 500 };
        layout(el, height);
        resize();
        expect(el.scrollTop).toBe(0);
        fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
        const fold = screen.getByRole("log").querySelector(".roll");
        expect(fold).not.toBeNull();
        if (rolling !== null) fold?.setAttribute("data-rolling", rolling);
        // A first frame that still fits, then the fold overflows.
        resize();
        height.scroll = 900;
        resize();
        expect(el.scrollTop).toBe(top);
      },
    );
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
    // A group that appears and disappears inside the after slot, on its own
    // state: the Timeline itself does not render.
    function AfterWait({ waits = "kid" }: { waits?: string }) {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            ask child
          </button>
          {open && (
            <div data-waits={waits} className="child-req">
              <div className="child-req-h">Update loom</div>
            </div>
          )}
          <button type="button" onClick={() => setOpen(false)}>
            answer child
          </button>
        </>
      );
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
    const plan = (seq = 20) =>
      mk(
        "plan.proposed",
        { requestId: "p", plan: "The plan" },
        { seq, turn: "t" },
      );
    const permission = (seq = 20) =>
      mk(
        "permission.requested",
        {
          requestId: "r",
          tool: "Bash",
          kind: "command",
          command: "run",
          mode: "auto",
          canAlwaysAllow: false,
        },
        { seq, turn: "t" },
      );
    const secret = (seq = 20) =>
      mk(
        "permission.requested",
        {
          requestId: "sec",
          tool: "mcp__flow__request_secret",
          kind: "secret",
          input: { name: "TOKEN" },
          mode: "auto",
          canAlwaysAllow: false,
        },
        { seq, turn: "t" },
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
    const view = (
      folded: Folded,
      readOnly = false,
      after?: ReactNode,
      pinAt?: number,
    ) => (
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        readOnly={readOnly}
        after={after}
        pinAt={pinAt}
      />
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

    it("opens at the end when a waiting card fits, and follows its growth", () => {
      const q = question("q");
      place({ "question:q": 1600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(1500);
      height.scroll = 2400;
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(1900);
    });

    it("moves to a waiting card that arrives while following", () => {
      const q = question("q");
      place({ "question:q": 700 });
      const { container, rerender } = render(view(revealed([])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(660);
    });

    it("leaves the view where the owner reads when a card arrives", () => {
      const q = question("q");
      place({ "question:q": 700 });
      const { container, rerender } = render(view(revealed([])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
      fireEvent.wheel(el, { deltaY: -120 });
      scrollTo(el, 1200);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(1200);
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

    it("keeps a held card on a send, follows at the end once it is answered", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q]), false, undefined, 0));
      expect(el.scrollTop).toBe(560);
      // A message sent while the card waits: the card keeps the view.
      rerender(view(revealed([q]), false, undefined, 1));
      expect(el.scrollTop).toBe(560);
      rerender(view(revealed([]), false, undefined, 1));
      expect(el.scrollTop).toBe(1500);
    });

    it("stays where the owner scrolled once a held card is answered", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      fireEvent.wheel(el, { deltaY: -120 });
      scrollTo(el, 400);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(400);
    });

    it("follows at the end again after scrolling down from a held card", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      scrollTo(el, 800);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
    });

    it("keeps the hold on an upward scroll it did not cause", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q])));
      expect(el.scrollTop).toBe(560);
      // The owner wheeled down a little; the browser then moved the view up.
      fireEvent.wheel(el, { deltaY: 120 });
      el.scrollTop = 400;
      fireEvent.scroll(el);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
    });

    it("opens at the first of two waiting cards", () => {
      const q1 = question("q1", 20);
      const q2 = question("q2", 21);
      place({ "question:q1": 400, "question:q2": 900 });
      const { container, rerender } = render(view(hidden([q1, q2])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q1, q2])));
      expect(el.scrollTop).toBe(360);
    });

    it("holds the first card when a second arrives, then moves on when it is answered", () => {
      const q1 = question("q1", 20);
      const q2 = question("q2", 21);
      place({ "question:q1": 400, "question:q2": 900 });
      const { container, rerender } = render(view(hidden([q1])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q1])));
      expect(el.scrollTop).toBe(360);
      // The second arrives while the first holds: nothing moves.
      rerender(view(revealed([q1, q2])));
      expect(el.scrollTop).toBe(360);
      // The first answered: the second's start.
      rerender(view(revealed([q2])));
      expect(el.scrollTop).toBe(860);
      // The second answered: the end, following.
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
    });

    it("rests on the first when a second card arrives and no longer fits", () => {
      const q1 = question("q1", 20);
      const q2 = question("q2", 21);
      place({ "question:q1": 1600, "question:q2": 1900 });
      const { container, rerender } = render(view(revealed([])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([])));
      expect(el.scrollTop).toBe(1500);
      // The first fits at the end: following stays there.
      rerender(view(revealed([q1])));
      expect(el.scrollTop).toBe(1500);
      // The second arrives; the two no longer fit: the first's start.
      height.scroll = 2400;
      rerender(view(revealed([q1, q2])));
      expect(el.scrollTop).toBe(1560);
    });

    it("stays at the end when a card arrives after the owner scrolled there", () => {
      const q1 = question("q1", 20);
      const q2 = question("q2", 21);
      place({ "question:q1": 400, "question:q2": 900 });
      const { container, rerender } = render(view(hidden([q1])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q1])));
      expect(el.scrollTop).toBe(360);
      fireEvent.wheel(el, { deltaY: 120 });
      scrollTo(el, 1500);
      expect(el.scrollTop).toBe(1500);
      // The second arrives; the owner is at the end and stays there.
      height.scroll = 2400;
      rerender(view(revealed([q1, q2])));
      expect(el.scrollTop).toBe(1900);
    });

    it("stays at the end when a later waiting card is answered", () => {
      const q1 = question("q1", 20);
      const q2 = question("q2", 21);
      place({ "question:q1": 1600, "question:q2": 1900 });
      const { container, rerender } = render(view(revealed([])));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q1, q2])));
      expect(el.scrollTop).toBe(1500);
      rerender(view(revealed([q1])));
      expect(el.scrollTop).toBe(1500);
    });

    it("shows a timeline only looked at at the end, as before", () => {
      const q = question("q");
      place({ "question:q": 600 });
      const { container, rerender } = render(view(hidden([q]), true));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([q]), true));
      expect(el.scrollTop).toBe(1500);
    });

    it("does not hold on an undecided permission whose turn went on", () => {
      const cards = [
        permission(20),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 1000 },
          { seq: 21, turn: "t" },
        ),
        mk("turn.started", { messageId: "m2" }, { seq: 22, turn: "t2" }),
        mk(
          "assistant.text",
          { blockId: "later", text: "Later output" },
          { seq: 23, turn: "t2" },
        ),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 1000 },
          { seq: 24, turn: "t2" },
        ),
      ];
      const { container, rerender } = render(view(hidden(cards, "done")));
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed(cards, "done")));
      expect(el.scrollTop).toBe(1500);
      // Still following after the reveal.
      height.scroll = 2400;
      rerender(view(revealed(cards, "done")));
      expect(el.scrollTop).toBe(1900);
    });

    it("waits on a later turn's question, not a permission from an ended turn", () => {
      const cards = [
        permission(20),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 1000 },
          { seq: 21, turn: "t" },
        ),
        mk(
          "message.user",
          { messageId: "m2", text: "Next", origin: "user" },
          { seq: 22, turn: "t2" },
        ),
        mk("turn.started", { messageId: "m2" }, { seq: 23, turn: "t2" }),
      ];
      const q = question("q", 24, "t2");
      place({ "question:q": 600 });
      const { container, rerender } = render(
        view(hidden([...cards, q], "question")),
      );
      const el = container.querySelector(".timeline") as HTMLElement;
      const height = { scroll: 2000 };
      layout(el, height);
      rerender(view(revealed([...cards, q], "question")));
      expect(el.scrollTop).toBe(560);
      // Answered: the old permission still waits undecided, but not for us.
      rerender(view(revealed(cards, "question")));
      expect(el.scrollTop).toBe(1500);
    });

    describe("with a ResizeObserver", () => {
      let resized: (() => void)[] = [];
      beforeEach(() => {
        resized = [];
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
      });
      afterEach(() => vi.unstubAllGlobals());
      const resize = () => act(() => resized.forEach((cb) => cb()));
      const size = (el: HTMLElement, client: number) =>
        Object.defineProperty(el, "clientHeight", {
          value: client,
          configurable: true,
        });

      it("keeps a held card's start when the view hides and shows", () => {
        const q = question("q");
        place({ "question:q": 600 });
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        // Hidden under a page: no layout to measure.
        size(el, 0);
        height.scroll = 0;
        resize();
        // Shown again: the card's start returns.
        size(el, 500);
        height.scroll = 2000;
        resize();
        expect(el.scrollTop).toBe(560);
      });

      it("rests a card that arrives with no layout once the view shows", () => {
        const q = question("q");
        place({ "question:q": 600 });
        const { container, rerender } = render(view(revealed([])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([])));
        expect(el.scrollTop).toBe(1500);
        // Hidden under a page; the card arrives meanwhile.
        size(el, 0);
        height.scroll = 0;
        resize();
        rerender(view(revealed([q])));
        // Shown again: the new card's start.
        size(el, 500);
        height.scroll = 2000;
        resize();
        expect(el.scrollTop).toBe(560);
      });

      it("re-aligns a held card's start when content above it grows", () => {
        const q = question("q");
        const tops = { "question:q": 600 };
        place(tops);
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        // Content above the card grew; nothing scrolled.
        tops["question:q"] = 1000;
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(960);
      });

      it("does not re-align a held card after the owner scrolled down", () => {
        const q = question("q");
        const tops = { "question:q": 600 };
        place(tops);
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        fireEvent.wheel(el, { deltaY: 120 });
        scrollTo(el, 800);
        // Content above grew; the owner has since scrolled down to the card.
        tops["question:q"] = 1000;
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(800);
      });

      it("does not re-align after the owner scrolled up, and an answer leaves it", () => {
        const q = question("q");
        const tops = { "question:q": 600 };
        place(tops);
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        fireEvent.wheel(el, { deltaY: -120 });
        scrollTo(el, 400);
        tops["question:q"] = 1000;
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(400);
        rerender(view(revealed([])));
        expect(el.scrollTop).toBe(400);
      });

      it("keeps a touched held card's place when the view hides and shows", () => {
        const q = question("q");
        place({ "question:q": 600 });
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        fireEvent.wheel(el, { deltaY: 120 });
        height.scroll = 4000;
        scrollTo(el, 1760);
        expect(el.scrollTop).toBe(1760);
        // Hidden under a page, then shown: the owner's place stays.
        size(el, 0);
        height.scroll = 0;
        resize();
        size(el, 500);
        height.scroll = 4000;
        resize();
        expect(el.scrollTop).toBe(1760);
      });

      it("keeps an after-slot hold when an own card arrives while hidden", () => {
        const q = question("q");
        place({ "question:q": 400 }, { kid: 600 });
        const { container, rerender } = render(
          view(revealed([]), false, <AfterWait />),
        );
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(560);
        // Hidden; an own card arrives meanwhile.
        size(el, 0);
        height.scroll = 0;
        resize();
        rerender(view(revealed([q]), false, <AfterWait />));
        // Shown again: still the held group's start, not the own card's.
        size(el, 500);
        height.scroll = 3000;
        resize();
        expect(el.scrollTop).toBe(560);
      });

      it("keeps the hold when a scrollbar press moves nothing", () => {
        const q = question("q");
        const tops = { "question:q": 600 };
        place(tops);
        const { container, rerender } = render(view(hidden([q])));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q])));
        expect(el.scrollTop).toBe(560);
        fireEvent.pointerDown(el);
        fireEvent.pointerUp(window);
        tops["question:q"] = 1000;
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(960);
      });

      it("rests on an after-slot group that appears while following", () => {
        place({}, { kid: 600 });
        const { container, rerender } = render(
          view(revealed([]), false, <AfterWait />),
        );
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([]), false, <AfterWait />));
        expect(el.scrollTop).toBe(1500);
        // The group appears in the after slot: no render of the timeline.
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(560);
      });

      it("keeps a held card when a group appears, and moves to it when the card is answered", () => {
        const q = question("q");
        place({ "question:q": 400 }, { kid: 900 });
        const { container, rerender } = render(
          view(hidden([q]), false, <AfterWait />),
        );
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q]), false, <AfterWait />));
        expect(el.scrollTop).toBe(360);
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(360);
        // The own card answered: the group's start.
        rerender(view(revealed([]), false, <AfterWait />));
        expect(el.scrollTop).toBe(860);
      });

      it("follows at the end once a held after-slot group disappears", () => {
        place({}, { kid: 600 });
        const { container } = render(view(revealed([]), false, <AfterWait />));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(560);
        fireEvent.click(screen.getByRole("button", { name: "answer child" }));
        resize();
        expect(el.scrollTop).toBe(1900);
        // Following again.
        height.scroll = 2800;
        resize();
        expect(el.scrollTop).toBe(2300);
      });

      it("leaves the view where the owner reads when a group appears", () => {
        place({}, { kid: 600 });
        const { container, rerender } = render(
          view(revealed([]), false, <AfterWait />),
        );
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([]), false, <AfterWait />));
        expect(el.scrollTop).toBe(1500);
        fireEvent.wheel(el, { deltaY: -120 });
        scrollTo(el, 1200);
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(1200);
      });

      it("tells an after-slot group from an own card with the same key text", () => {
        const q = question("q");
        place({ "question:q": 400 }, { "question:q": 900 });
        const { container, rerender } = render(
          view(hidden([q]), false, <AfterWait waits="question:q" />),
        );
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([q]), false, <AfterWait waits="question:q" />));
        expect(el.scrollTop).toBe(360);
        fireEvent.click(screen.getByRole("button", { name: "ask child" }));
        height.scroll = 2400;
        resize();
        expect(el.scrollTop).toBe(360);
        // The own card answered: the group, not the same key text, remains.
        rerender(view(revealed([]), false, <AfterWait waits="question:q" />));
        expect(el.scrollTop).toBe(860);
      });
    });

    it.each([
      ["a plan", plan(), "plan:p", "plan"],
      ["a permission", permission(), "perm:r", "approval"],
      ["a secret request", secret(), "perm:sec", "approval"],
    ] as const)(
      "opens at the start of %s on reveal",
      (_, card, key, status) => {
        place({ [key]: 600 });
        const { container, rerender } = render(view(hidden([card], status)));
        const el = container.querySelector(".timeline") as HTMLElement;
        const height = { scroll: 2000 };
        layout(el, height);
        rerender(view(revealed([card], status)));
        expect(el.scrollTop).toBe(560);
      },
    );
  });
});

describe("Timeline: one live indication, at the bottom", () => {
  const t = "t";
  const pt = (name: string, raw: object, seq: number, parent?: string) =>
    mk(
      "provider.passthrough",
      { provider: "claude", name, raw: { type: "system", ...raw } },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );
  const tool = (id: string, seq: number, extra: object = {}) =>
    mk(
      "tool.started",
      { toolId: id, name: "Bash", kind: "bash", command: id, ...extra },
      { seq, turn: t },
    );
  const done = (id: string, seq: number) =>
    mk("tool.finished", { toolId: id, status: "ok" }, { seq, turn: t });
  const text = (id: string, seq: number) =>
    mk("assistant.text", { blockId: id, text: `Text ${id}` }, { seq, turn: t });
  const start = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const spinners = () => document.querySelectorAll(".spin");

  it("reads a group closed by text as finished at once", () => {
    const events = [
      start,
      tool("a", 2),
      done("a", 3),
      tool("b", 4),
      done("b", 5),
      text("x", 6),
    ];
    const { container, rerender } = show(foldEvents(stateOf(events)), true);
    const closed = screen.getByRole("button", { name: line("2 steps") });
    expect(closed.querySelector(".spin")).toBeNull();
    // The clock and the dots went to the indicator below the text.
    expect(spinners()).toHaveLength(0);
    const working = container.querySelector(".working") as HTMLElement;
    expect(working).toHaveTextContent(/^Working for [^·]+$/);
    expect(container.querySelector(".tl")?.lastElementChild).toBe(working);
    // The next step opens the live group at the bottom; the indicator goes.
    rerender(
      <Timeline
        sessionId="s1"
        folded={foldEvents(stateOf([...events, tool("c", 7)]))}
        working
      />,
    );
    expect(container.querySelector(".working")).toBeNull();
    expect(
      screen.getByRole("button", { name: /^Working for .*·\s*Running c$/ }),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: line("2 steps") })).toBeVisible();
  });

  it("hands the live line to the indicator while text streams below it", () => {
    const events = [start, tool("a", 2), done("a", 3)];
    const { container } = render(
      <Timeline
        sessionId="s1"
        folded={foldEvents(stateOf(events, [{ blockId: "y", text: "Wri" }]))}
        working
      />,
    );
    expect(screen.getByRole("button", { name: line("1 step") })).toBeVisible();
    expect(container.querySelector(".working")).not.toBeNull();
  });

  it("puts a background subagent's later steps under it, quietly running", () => {
    const events = [
      start,
      tool("ag", 2, { name: "Agent", kind: "subagent", description: "dig" }),
      pt(
        "system/task_started",
        { task_id: "k", tool_use_id: "ag", is_backgrounded: true },
        3,
        "ag",
      ),
      done("ag", 4),
      text("x", 5),
      tool("c", 6),
      // The subagent's step after the text.
      mk(
        "tool.started",
        { toolId: "n", name: "Read", kind: "read", path: "deep.go" },
        { seq: 7, turn: t, parentTool: "ag" },
      ),
    ];
    show(foldEvents(stateOf(events)), true);
    // The earlier group counts it and says it runs, without a spinner.
    const earlier = screen.getByRole("button", {
      name: line("2 steps", "2 running"),
    });
    expect(earlier.querySelector(".spin")).toBeNull();
    const live = screen.getByRole("button", {
      name: /^Working for .*·\s*Running c$/,
    });
    expect(spinners()).toHaveLength(0);
    expect(document.querySelectorAll(".dots")).toHaveLength(1);
    expect(live.querySelector(".dots")).not.toBeNull();
    fireEvent.click(live);
    expect(screen.queryByTestId("tool:n")).toBeNull();
    fireEvent.click(earlier);
    expect(row("tool:n")).toHaveClass("nested");
    expect(row("tool:n").closest(".fold")).toBe(earlier.closest(".fold"));
  });

  it("ends a background task on its row above the text, labelled as such", () => {
    const events = [
      start,
      pt(
        "system/task_started",
        { task_id: "w", description: "watch the logs", is_backgrounded: true },
        2,
      ),
      text("x", 3),
      pt("system/task_notification", { task_id: "w", status: "completed" }, 4),
    ];
    show(foldEvents(stateOf(events)), true);
    expect(screen.getAllByRole("button")).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: line("1 step") }));
    expect(row("task:w:2")).toHaveTextContent(
      "Background task watch the logsfinished",
    );
    expect(spinners()).toHaveLength(0);
  });

  it("shows a task moved to the background as running, not as a step", () => {
    const events = [
      start,
      tool("ag", 2, { name: "Agent", kind: "subagent", description: "dig" }),
      pt("system/task_started", { task_id: "k", tool_use_id: "ag" }, 3, "ag"),
      pt(
        "system/task_updated",
        { task_id: "k", patch: { is_backgrounded: true } },
        4,
      ),
      done("ag", 5),
      tool("b", 6),
      done("b", 7),
      pt(
        "system/task_updated",
        { task_id: "k", patch: { description: "dig deeper" } },
        8,
      ),
    ];
    show(foldEvents(stateOf(events)), true);
    // The line's step is the last call, not the patch.
    const head = screen.getByRole("button", {
      name: /^Working for .*·\s*Ran b$/,
    });
    fireEvent.click(head);
    expect(row("tool:ag")).toHaveTextContent(
      "Subagent digrunning in background",
    );
    expect(row("tool:ag").querySelector(".spin")).not.toBeNull();
    expect(screen.queryByText(en.timeline.passthrough)).toBeNull();
  });

  it("keeps ambient tasks out of spinners, counts and the current step", () => {
    const events = [
      start,
      tool("a", 2),
      done("a", 3),
      tool("bg", 4),
      pt(
        "system/task_started",
        {
          task_id: "k",
          tool_use_id: "bg",
          is_backgrounded: true,
          ambient: true,
        },
        5,
        "bg",
      ),
      done("bg", 6),
      pt(
        "system/task_started",
        { task_id: "m", description: "watch CI", ambient: true },
        7,
      ),
    ];
    const { rerender } = show(foldEvents(stateOf(events)), true);
    const head = screen.getByRole("button", {
      name: /^Working for .*·\s*Ran bg$/,
    });
    fireEvent.click(head);
    expect(row("tool:bg").querySelector(".spin")).toBeNull();
    expect(row("tool:bg")).toHaveTextContent(/^Ran bg$/);
    expect(row("task:m:7").querySelector(".spin")).toBeNull();
    expect(row("task:m:7")).toHaveTextContent(/^Subagent watch CI$/);
    rerender(
      <Timeline
        sessionId="s1"
        folded={foldEvents(
          stateOf([
            ...events,
            mk(
              "turn.ended",
              { outcome: "completed", durationMs: 5000 },
              { seq: 8, turn: t },
            ),
          ]),
        )}
        working={false}
      />,
    );
    expect(
      screen.getByRole("button", { name: line("Worked for 5s", "2 steps") }),
    ).toBeVisible();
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

describe("Timeline line upkeep", () => {
  afterEach(() => vi.useRealTimers());

  it("shows the right duration at once when the tab is back in view", () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    vi.setSystemTime(new Date("2026-11-26T12:00:10Z"));
    show(running(2), true);
    const head = screen.getByRole("button", { name: /^Working for / });
    expect(head).toHaveTextContent(/^Working for 10s/);
    // Hidden: the timers stall; the clock moves on.
    vi.setSystemTime(new Date("2026-11-26T12:07:10Z"));
    Object.defineProperty(document, "visibilityState", {
      value: "visible",
      configurable: true,
    });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(head).toHaveTextContent(/^Working for 7m 10s/);
  });

  it("shows a long running call's time on its row", () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    vi.setSystemTime(new Date("2026-11-26T12:00:05Z"));
    show(running(2), true);
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    // A quick call stays quiet.
    expect(row("tool:s2").querySelector(".tsrc")).toBeNull();
    expect(row("tool:s2")).not.toHaveTextContent(/\d+s$/);
    vi.setSystemTime(new Date("2026-11-26T12:04:12Z"));
    Object.defineProperty(document, "visibilityState", {
      value: "visible",
      configurable: true,
    });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(row("tool:s2")).toHaveTextContent(/4m 12s$/);
    // A finished call has its result there, no clock.
    expect(row("tool:s1").querySelector(".tsrc")).toBeNull();
    expect(row("tool:s1")).not.toHaveTextContent(/\d+s$/);
  });

  it("keeps focus, name and expanded state on the toggle as steps arrive", () => {
    const { rerender } = show(running(3), true);
    const head = screen.getByRole("button", { name: /^Working for .*step 3$/ });
    head.focus();
    expect(head).toHaveAttribute("aria-expanded", "false");
    rerender(<Timeline sessionId="s1" folded={running(4)} working />);
    expect(document.activeElement).toBe(head);
    expect(head).toHaveAccessibleName(/^Working for .*step 4$/);
    // Text closes the group under the focus: same toggle, now its size.
    const closed = running(4, [
      mk(
        "tool.finished",
        { toolId: "s4", status: "ok" },
        { seq: 90, turn: "t" },
      ),
      mk(
        "assistant.text",
        { blockId: "z", text: "So." },
        { seq: 91, turn: "t" },
      ),
    ]);
    rerender(<Timeline sessionId="s1" folded={closed} working />);
    expect(document.activeElement).toBe(head);
    expect(head).toHaveAccessibleName(line("4 steps"));
  });

  it("keeps an opened group open when the log is read again from the start", () => {
    const reread = (f: TypedEvent[]) =>
      f.map((e) => JSON.parse(JSON.stringify(e)) as TypedEvent);
    // Steps s1..sn, the agent's text after the third.
    const base = (n: number) => {
      const events: TypedEvent[] = [
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      ];
      for (let i = 1; i <= n; i++) {
        const seq = 3 * i;
        events.push(
          mk(
            "tool.started",
            { toolId: `s${i}`, name: "Bash", kind: "bash", command: `s${i}` },
            { seq, turn: "t" },
          ),
          mk(
            "tool.finished",
            { toolId: `s${i}`, status: "ok" },
            { seq: seq + 1, turn: "t" },
          ),
        );
        if (i === 3) {
          events.push(
            mk(
              "assistant.text",
              { blockId: "x", text: "x" },
              { seq: seq + 2, turn: "t" },
            ),
          );
        }
      }
      return events;
    };
    const { rerender } = show(foldEvents(stateOf(base(5))), true);
    const first = screen.getByRole("button", { name: /^3 steps/ });
    fireEvent.click(first);
    expect(first).toHaveAttribute("aria-expanded", "true");
    // A reconnect re-reads the log: new objects, the same events, and more.
    rerender(
      <Timeline
        sessionId="s1"
        folded={foldEvents(stateOf(reread(base(6))))}
        working
      />,
    );
    expect(screen.getByRole("button", { name: /^3 steps/ })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    expect(
      screen.getByRole("button", { name: /^Working for / }),
    ).toHaveAttribute("aria-expanded", "false");
  });
});

describe("Timeline: subagents and tasks across turns", () => {
  const pt = (name: string, raw: object, seq: number, extra: object = {}) =>
    mk(
      "provider.passthrough",
      { provider: "claude", name, raw: { type: "system", ...raw } },
      { seq, ...extra },
    );
  const agent = (seq: number, turn: string) =>
    mk(
      "tool.started",
      { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
      { seq, turn },
    );
  const indications = () =>
    document.querySelectorAll(".fold-head.live, .working").length;

  it("shows a subagent's text under its row, the live line still last", () => {
    const events = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      agent(2, "t"),
      mk(
        "assistant.text",
        { blockId: "s:0", text: "Looking at the store, then the migrations." },
        { seq: 3, turn: "t", parentTool: "ag" },
      ),
      mk(
        "tool.started",
        { toolId: "n", name: "Read", kind: "read", path: "deep.go" },
        { seq: 4, turn: "t", parentTool: "ag" },
      ),
    ];
    const { container } = show(foldEvents(stateOf(events)), true);
    expect(container.querySelector(".answer")).toBeNull();
    expect(indications()).toBe(1);
    const head = screen.getByRole("button", { name: /^Working for / });
    expect(head).toHaveTextContent(/Reading deep\.go$/);
    fireEvent.click(head);
    const note = row("note:s:0");
    expect(note).toHaveClass("nested");
    expect(note).toHaveTextContent(
      "Looking at the store, then the migrations.",
    );
    expect(note.compareDocumentPosition(row("tool:n"))).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
  });

  it("says nothing of the background for a task in the foreground", () => {
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          pt(
            "system/task_started",
            { task_id: "w", description: "dig", is_backgrounded: false },
            2,
            { turn: "t" },
          ),
        ]),
      ),
      true,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    expect(row("task:w:2")).toHaveTextContent(/^Subagent dig$/);
    expect(row("task:w:2").querySelector(".spin")).not.toBeNull();
  });

  it("ends a task's row of an earlier turn when it runs again in a later one", () => {
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m1" }, { seq: 1, turn: "t1" }),
          pt(
            "system/task_started",
            {
              task_id: "w",
              run_id: "r1",
              description: "watch",
              is_backgrounded: true,
            },
            2,
            { turn: "t1" },
          ),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 5000 },
            { seq: 3, turn: "t1" },
          ),
          mk("turn.started", { messageId: "m2" }, { seq: 4, turn: "t2" }),
          pt("system/task_started", { task_id: "w", run_id: "r2" }, 5, {
            turn: "t2",
          }),
        ]),
      ),
      true,
    );
    const earlier = screen.getByRole("button", {
      name: line("Worked for 5s", "1 step"),
    });
    fireEvent.click(earlier);
    expect(row("task:w:2")).toHaveTextContent(
      "Background task watchcontinued below",
    );
    expect(row("task:w:2").querySelector(".spin")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Working for / }));
    expect(row("task:w:5")).toHaveTextContent(
      "Background task watchrunning in background",
    );
  });

  // A background subagent of turn t1, still at work after t1 ended.
  const head = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
    agent(2, "t1"),
    pt(
      "system/task_started",
      { task_id: "k", tool_use_id: "ag", is_backgrounded: true },
      3,
      { turn: "t1", parentTool: "ag" },
    ),
    mk("tool.finished", { toolId: "ag", status: "ok" }, { seq: 4, turn: "t1" }),
    mk(
      "assistant.text",
      { blockId: "x", text: "It digs on its own." },
      { seq: 5, turn: "t1" },
    ),
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 5000 },
      { seq: 6, turn: "t1" },
    ),
  ];
  const late = (seq: number, turn?: string) =>
    mk(
      "tool.started",
      { toolId: "n", name: "Read", kind: "read", path: "deep.go" },
      { seq, parentTool: "ag", ...(turn && { turn }) },
    );

  it("shows work running after its turn on the turn's line and at the bottom", () => {
    const { container } = show(foldEvents(stateOf([...head, late(7)])));
    const earlier = screen.getByRole("button", {
      name: line("Worked for 5s", "2 steps", "2 running"),
    });
    const working = container.querySelector(".working") as HTMLElement;
    expect(working).toHaveTextContent(/^1 task runs in the background$/);
    expect(container.querySelector(".tl")?.lastElementChild).toBe(working);
    expect(indications()).toBe(1);
    fireEvent.click(earlier);
    expect(row("tool:n")).toHaveTextContent("Reading deep.go");
    expect(row("tool:n").querySelector(".spin")).not.toBeNull();
    expect(row("tool:ag").querySelector(".spin")).not.toBeNull();
  });

  it("shows it on the earlier line while the next turn has the live line", () => {
    show(
      foldEvents(
        stateOf([
          ...head,
          mk("turn.started", { messageId: "m2" }, { seq: 7, turn: "t2" }),
          late(8, "t2"),
          mk(
            "tool.started",
            { toolId: "b", name: "Bash", kind: "bash", command: "make" },
            { seq: 9, turn: "t2" },
          ),
        ]),
      ),
      true,
    );
    expect(
      screen.getByRole("button", {
        name: line("Worked for 5s", "2 steps", "2 running"),
      }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: /^Working for .*Running make$/ }),
    ).toBeVisible();
    expect(indications()).toBe(1);
  });

  it("stops once a new host runs the session", () => {
    const { container } = show(
      foldEvents(
        stateOf([
          ...head,
          late(7),
          mk("session.resumed", { reason: "message" }, { seq: 8 }),
        ]),
      ),
    );
    expect(
      screen.getByRole("button", { name: line("Worked for 5s", "2 steps") }),
    ).toBeVisible();
    expect(container.querySelector(".working")).toBeNull();
    expect(document.querySelectorAll(".spin")).toHaveLength(0);
  });

  it("counts failures only among the steps a line counts", () => {
    const ambient = (id: string, seq: number, status?: string) =>
      pt(
        status ? "system/task_notification" : "system/task_started",
        { task_id: id, ambient: true, ...(status && { status }) },
        seq,
        { turn: "t" },
      );
    show(
      foldEvents(
        stateOf([
          mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
          ambient("m1", 2),
          ambient("m1", 3, "failed"),
          mk(
            "assistant.text",
            { blockId: "x", text: "Next." },
            { seq: 4, turn: "t" },
          ),
          mk(
            "tool.started",
            { toolId: "a", name: "Read", kind: "read", path: "a.go" },
            { seq: 5, turn: "t" },
          ),
          mk(
            "tool.finished",
            { toolId: "a", status: "ok" },
            { seq: 6, turn: "t" },
          ),
          ambient("m2", 7),
          ambient("m2", 8, "failed"),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 2000 },
            { seq: 9, turn: "t" },
          ),
        ]),
      ),
    );
    expect(screen.getByRole("button", { name: /^Activity$/ })).toBeVisible();
    expect(
      screen.getByRole("button", { name: line("Worked for 2s", "1 step") }),
    ).toBeVisible();
  });
});

describe("Timeline follow over nested scrollers", () => {
  // jsdom has no layout: sizes by hand, as in "Timeline scroll".
  function layout(
    el: HTMLElement,
    size: { scroll: number; client: number },
    top = { v: 0 },
  ) {
    Object.defineProperty(el, "clientHeight", {
      get: () => size.client,
      configurable: true,
    });
    Object.defineProperty(el, "scrollHeight", {
      get: () => size.scroll,
      configurable: true,
    });
    Object.defineProperty(el, "scrollTop", {
      get: () => top.v,
      set: (v: number) => {
        top.v = Math.max(0, Math.min(v, size.scroll - size.client));
      },
      configurable: true,
    });
    return top;
  }
  const t = "t";
  const events = (n: number) => {
    const out: TypedEvent[] = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      mk(
        "assistant.text",
        { blockId: "c", text: "```\n" + "line\n".repeat(40) + "```" },
        { seq: 2, turn: t },
      ),
    ];
    for (let i = 1; i <= n; i++) {
      out.push(
        mk(
          "tool.started",
          { toolId: `s${i}`, name: "Bash", kind: "bash", command: `s${i}` },
          { seq: 2 + i, turn: t },
        ),
      );
    }
    return foldEvents(stateOf(out));
  };

  function setup() {
    const { container, rerender } = show(events(1), true);
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 2000, client: 500 };
    layout(el, height);
    const pre = container.querySelector(".answer pre") as HTMLElement;
    pre.style.overflowY = "auto";
    const inner = layout(pre, { scroll: 600, client: 200 });
    const at = (n: number) =>
      rerender(<Timeline sessionId="s1" folded={events(n)} working />);
    at(2);
    expect(el.scrollTop).toBe(1500);
    return { el, pre, inner, height, at };
  }

  it.each([
    [
      "a wheel up",
      (pre: HTMLElement) => fireEvent.wheel(pre, { deltaY: -120 }),
    ],
    [
      "a finger dragging down",
      (pre: HTMLElement) => {
        fireEvent.touchStart(pre, { touches: [{ clientY: 100 }] });
        fireEvent.touchMove(pre, { touches: [{ clientY: 160 }] });
      },
    ],
  ])("keeps following on %s that scrolls a nested block", (_, input) => {
    const { el, pre, inner, height, at } = setup();
    inner.v = 120;
    input(pre);
    height.scroll = 2400;
    at(3);
    expect(el.scrollTop).toBe(1900);
    // The block is at its top: the same input scrolls the timeline.
    inner.v = 0;
    input(pre);
    el.scrollTop = 1800;
    height.scroll = 2600;
    at(4);
    expect(el.scrollTop).toBe(1800);
  });

  it("drops the scrollbar press's release listener when the press is cancelled", () => {
    const { el } = setup();
    const add = vi.spyOn(window, "addEventListener");
    const remove = vi.spyOn(window, "removeEventListener");
    fireEvent.pointerDown(el);
    const added = add.mock.calls
      .filter(([type]) => type === "pointerup" || type === "pointercancel")
      .map(([type, fn]) => [type, fn]);
    expect(added.map(([type]) => type).sort()).toEqual([
      "pointercancel",
      "pointerup",
    ]);
    fireEvent.pointerCancel(window);
    for (const [type, fn] of added) {
      expect(remove).toHaveBeenCalledWith(type, fn);
    }
    add.mockRestore();
    remove.mockRestore();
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

  it("reads the log back to the summary's last seq before it speaks", () => {
    function Live() {
      const stream = useSessionStream("s1", {
        EventSource: FakeEventSource,
        sinceSeq: 28,
      });
      const folded = foldEvents(stream);
      return (
        <Timeline
          sessionId="s1"
          folded={folded}
          working={folded.status === "working"}
        />
      );
    }
    FakeEventSource.reset();
    clearSessionStreamCache();
    vi.useFakeTimers();
    try {
      render(<Live />);
      const es = FakeEventSource.last();
      act(() => {
        es.open();
        for (const l of fixtureLines("demo.jsonl")) es.emit("flow", l);
        // No stream.caught_up: the pause ends the hold.
        vi.advanceTimersByTime(600);
      });
      expect(screen.getByRole("log").children.length).toBeGreaterThan(0);
      expect(screen.getByRole("status")).toBeEmptyDOMElement();
      act(() => {
        es.emit(
          "flow",
          mk("session.status", { status: "approval" }, { seq: 29 }),
        );
        vi.advanceTimersByTime(16);
      });
      expect(screen.getByRole("status")).toHaveTextContent(/^Waiting for you$/);
    } finally {
      vi.useRealTimers();
    }
  });

  function Live({ sinceSeq }: { sinceSeq: number }) {
    const stream = useSessionStream("s1", {
      EventSource: FakeEventSource,
      sinceSeq,
    });
    const folded = foldEvents(stream);
    return (
      <Timeline
        sessionId="s1"
        folded={folded}
        working={folded.status === "working"}
      />
    );
  }

  it("stays silent when the read-back and caught_up come in one batch", () => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    vi.useFakeTimers();
    try {
      render(<Live sinceSeq={28} />);
      const es = FakeEventSource.last();
      act(() => {
        es.open();
        for (const l of fixtureLines("demo.jsonl")) es.emit("flow", l);
        es.emit("flow", mk("stream.caught_up", { seq: 28 }));
        vi.advanceTimersByTime(16);
      });
      expect(screen.getByRole("status")).toBeEmptyDOMElement();
      act(() => {
        es.emit(
          "flow",
          mk("session.status", { status: "approval" }, { seq: 29 }),
        );
        vi.advanceTimersByTime(16);
      });
      expect(screen.getByRole("status")).toHaveTextContent(/^Waiting for you$/);
    } finally {
      vi.useRealTimers();
    }
  });

  it("reads back what came since a remembered state, shown at once", () => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    vi.useFakeTimers();
    try {
      const working = [
        ...fixtureEvents("demo.jsonl"),
        mk("turn.started", { messageId: "m" }, { seq: 29, turn: "t-2" }),
        mk("session.status", { status: "working" }, { seq: 30, turn: "t-2" }),
      ];
      const first = render(<Live sinceSeq={30} />);
      const es = FakeEventSource.last();
      act(() => {
        es.open();
        for (const e of working) es.emit("flow", e);
        es.emit("flow", mk("stream.caught_up", { seq: 30 }));
        vi.advanceTimersByTime(16);
      });
      first.unmount();

      // Reopened with the summary at 40: 31..40 happened meanwhile, ending
      // the turn.
      render(<Live sinceSeq={40} />);
      expect(screen.getByRole("log")).not.toHaveAttribute("aria-busy");
      expect(
        screen.getByText(/^The sidebar width resets on every reload/),
      ).toBeInTheDocument();
      const region = screen.getByRole("status");
      expect(region).toBeEmptyDOMElement();
      const again = FakeEventSource.last();
      act(() => {
        again.open();
        for (let seq = 31; seq < 40; seq++) {
          again.emit(
            "flow",
            mk("session.status", { status: "working" }, { seq, turn: "t-2" }),
          );
        }
        again.emit(
          "flow",
          mk("session.status", { status: "done" }, { seq: 40 }),
        );
        vi.advanceTimersByTime(16);
      });
      expect(region).toBeEmptyDOMElement();
      act(() => {
        again.emit("flow", mk("stream.caught_up", { seq: 40 }));
        vi.advanceTimersByTime(16);
      });
      expect(region).toBeEmptyDOMElement();
      act(() => {
        again.emit(
          "flow",
          mk("session.status", { status: "approval" }, { seq: 41 }),
        );
        vi.advanceTimersByTime(16);
      });
      expect(region).toHaveTextContent(/^Waiting for you$/);
    } finally {
      vi.useRealTimers();
    }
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

  it("stays hidden while frames of the read-back are held back", () => {
    const held = (n: number) =>
      foldEvents({
        ...stateOf(events.slice(0, n)),
        replayTo: 99,
        reading: true,
      });
    // Empty or not, past every timer.
    const { rerender } = render(view(held(0)));
    wait(6000);
    expect(pending()).toBe(true);
    rerender(view(held(10)));
    wait(6000);
    expect(pending()).toBe(true);
    // The hold ended without the stream's word: the timers run from there.
    rerender(view(at(20, 99)));
    wait(599);
    expect(pending()).toBe(true);
    wait(1);
    expect(pending()).toBe(false);
  });

  it("short of the summary's seq, waits out a pause in the burst", () => {
    const { rerender } = render(view(at(0, 99)));
    rerender(view(at(10, 99)));
    wait(300);
    expect(pending()).toBe(true);
    rerender(view(at(20, 99)));
    wait(599);
    expect(pending()).toBe(true);
    wait(1);
    expect(pending()).toBe(false);
  });

  it("does not count live text as the read-back going on", () => {
    const { rerender } = render(view(at(10, 99)));
    wait(400);
    rerender(view(at(10, 99, [{ blockId: "z", text: "a" }])));
    wait(100);
    rerender(view(at(10, 99, [{ blockId: "z", text: "ab" }])));
    wait(99);
    expect(pending()).toBe(true);
    wait(1);
    expect(pending()).toBe(false);
  });

  it("shows an empty stream after a while", () => {
    render(view(at(0, 28)));
    wait(1499);
    expect(pending()).toBe(true);
    wait(1);
    expect(pending()).toBe(false);
  });

  it("shows after the longest wait while events keep coming", () => {
    const { rerender } = render(view(at(0, 999)));
    for (let n = 1; n <= 50; n++) {
      wait(n === 50 ? 99 : 100);
      rerender(view(at(n, 999)));
    }
    expect(pending()).toBe(true);
    wait(1);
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

  it("appears at the bottom, whatever input came while hidden", () => {
    const { container, rerender } = render(view(at(0, 28)));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 500 };
    let top = 0;
    Object.defineProperty(el, "clientHeight", { value: 500 });
    Object.defineProperty(el, "scrollHeight", { get: () => height.scroll });
    Object.defineProperty(el, "scrollTop", {
      get: () => top,
      set: (v: number) => {
        top = Math.max(0, Math.min(v, height.scroll - 500));
      },
    });
    height.scroll = 1500;
    rerender(view(at(10, 28)));
    expect(el.scrollTop).toBe(1000);
    // A wheel up on the blank pane stops following.
    fireEvent.wheel(el, { deltaY: -120 });
    height.scroll = 3300;
    rerender(view(at(28, 28)));
    expect(el.scrollTop).toBe(1000);
    expect(pending()).toBe(true);
    wait(150);
    expect(pending()).toBe(false);
    expect(el.scrollTop).toBe(height.scroll - el.clientHeight);
  });

  it("shows at the bottom on stream.caught_up, without waiting", () => {
    const { container, rerender } = render(view(at(0, 28)));
    const el = container.querySelector(".timeline") as HTMLElement;
    const height = { scroll: 500 };
    let top = 0;
    Object.defineProperty(el, "clientHeight", { value: 500 });
    Object.defineProperty(el, "scrollHeight", { get: () => height.scroll });
    Object.defineProperty(el, "scrollTop", {
      get: () => top,
      set: (v: number) => {
        top = Math.max(0, Math.min(v, height.scroll - 500));
      },
    });
    height.scroll = 3300;
    rerender(view(at(28, 28)));
    expect(pending()).toBe(true);
    let s = stateOf(events.slice(0, 28));
    s = reduceStream(
      { ...s, replayTo: 28 },
      { type: "event", event: mk("stream.caught_up", { seq: 28 }) },
    );
    const folded = foldEvents(s);
    expect(folded.ended).toBe(true);
    expect(folded.replay).toBe(false);
    rerender(view(folded));
    expect(pending()).toBe(false);
    expect(el.scrollTop).toBe(height.scroll - el.clientHeight);
  });

  it("shows on stream.caught_up behind a summary seq the log never reaches", () => {
    const { rerender } = render(view(at(10, 99)));
    expect(pending()).toBe(true);
    const s = reduceStream(
      { ...stateOf(events.slice(0, 10)), replayTo: 99 },
      { type: "event", event: mk("stream.caught_up", { seq: 10 }) },
    );
    rerender(view(foldEvents(s)));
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

  it("applies a batch window's frames at once, and a reopen after them", () => {
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.caughtUp();
      for (const line of fixtureLines("demo.jsonl").slice(0, 3)) {
        es.emit("flow", line);
      }
      vi.advanceTimersByTime(15);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    act(() => vi.advanceTimersByTime(1));
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    expect(screen.getByTestId("count")).toHaveTextContent("3");
    // A reopen does not overtake what is queued: the delta comes first and
    // the reopen clears it.
    act(() => {
      es.emit("flow", mk("assistant.text_delta", { blockId: "b", text: "Hi" }));
      es.emit("flow", fixtureLines("demo.jsonl")[3]);
      es.open();
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("4");
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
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

  it("without the marker, ends the hold on a pause in the frames", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 3)) es.emit("flow", line);
      vi.advanceTimersByTime(599);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    // A frame starts the pause again.
    act(() => {
      es.emit("flow", lines[3]);
      vi.advanceTimersByTime(599);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    act(() => vi.advanceTimersByTime(1));
    expect(screen.getByTestId("seq")).toHaveTextContent("4");
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    expect(screen.getByTestId("caught")).toHaveTextContent("no");
    // From there the stream is live.
    act(() => es.emit("flow", lines[4]));
    flushBatch();
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
  });

  it("holds the read-back of a reopened stream again", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 3)) es.emit("flow", line);
      es.caughtUp(3);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    act(() => {
      es.open();
      for (const line of lines.slice(3, 6)) es.emit("flow", line);
      vi.advanceTimersByTime(100);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    // The stream breaks before its end: what it left held stays held, not
    // shown and not lost, its live text is dropped.
    act(() => {
      es.emit("flow", mk("assistant.text_delta", { blockId: "z", text: "Hi" }));
      es.open();
      es.emit("flow", lines[6]);
      vi.advanceTimersByTime(100);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    act(() => es.caughtUp(7));
    expect(screen.getByTestId("seq")).toHaveTextContent("7");
    expect(screen.getByTestId("count")).toHaveTextContent("7");
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
  });

  it("does not take live text for the read-back going on", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 3)) es.emit("flow", line);
    });
    // An agent writing all along: the pause in the log's events counts.
    for (let i = 0; i < 5; i++) {
      act(() => {
        vi.advanceTimersByTime(100);
        es.emit(
          "flow",
          mk("assistant.text_delta", { blockId: "z", text: "a" }),
        );
      });
    }
    expect(screen.getByTestId("seq")).toHaveTextContent("0");
    act(() => vi.advanceTimersByTime(100));
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    expect(screen.getByTestId("live")).toHaveTextContent("aaaaa");
  });

  it("holds no longer than its longest, then goes on in batches", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => es.open());
    // A frame every 500 ms: no pause ends the hold.
    for (let i = 0; i < 10; i++) {
      act(() => {
        es.emit("flow", lines[i]);
        vi.advanceTimersByTime(499);
      });
      expect(screen.getByTestId("seq")).toHaveTextContent("0");
    }
    act(() => vi.advanceTimersByTime(10));
    expect(screen.getByTestId("seq")).toHaveTextContent("10");
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    act(() => es.emit("flow", lines[10]));
    flushBatch();
    expect(screen.getByTestId("seq")).toHaveTextContent("11");
  });

  it("does not hold the next read-back of a stream without the marker", () => {
    const lines = fixtureLines("demo.jsonl");
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 3)) es.emit("flow", line);
      vi.advanceTimersByTime(600);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("3");
    act(() => {
      es.open();
      es.emit("flow", lines[3]);
    });
    flushBatch();
    expect(screen.getByTestId("seq")).toHaveTextContent("4");
    // A marker after all: the stream has one, the next read-back is held.
    act(() => es.caughtUp(4));
    flushBatch();
    act(() => {
      es.open();
      es.emit("flow", lines[4]);
      vi.advanceTimersByTime(100);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("4");
    act(() => es.caughtUp(5));
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
  });

  it("takes the mark off when a broken read-back held live text only", () => {
    render(<Probe id="s1" />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.emit("flow", mk("assistant.text_delta", { blockId: "z", text: "a" }));
    });
    expect(screen.getByTestId("reading")).toHaveTextContent("yes");
    act(() => {
      es.open();
      vi.advanceTimersByTime(600);
    });
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
  });

  it("remembers what a read-back held when its view goes away", () => {
    const onStatus = vi.fn();
    const lines = fixtureLines("demo.jsonl");
    const first = render(<Probe id="s1" onStatus={onStatus} />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      for (const line of lines.slice(0, 5)) es.emit("flow", line);
      es.emit("flow", mk("assistant.text_delta", { blockId: "z", text: "a" }));
    });
    expect(onStatus).not.toHaveBeenCalled();
    first.unmount();
    // Its statuses are heard with it: they do not come again.
    expect(onStatus).toHaveBeenCalledTimes(1);
    expect(onStatus).toHaveBeenCalledWith("working");

    render(<Probe id="s1" onStatus={onStatus} />);
    // A head start, the read-back goes on from there.
    expect(screen.getByTestId("seq")).toHaveTextContent("5");
    expect(screen.getByTestId("reading")).toHaveTextContent("no");
    expect(screen.getByTestId("live")).toBeEmptyDOMElement();
    const again = FakeEventSource.last();
    expect(again.url).toBe("/api/sessions/s1/events?after=5");
    act(() => {
      again.open();
      for (const line of lines.slice(5, 8)) again.emit("flow", line);
      again.caughtUp(8);
    });
    expect(screen.getByTestId("seq")).toHaveTextContent("8");
    expect(onStatus).toHaveBeenCalledTimes(1);
  });

  it("hears a status once, not again for a frame dropped at unmount", () => {
    const onStatus = vi.fn();
    const lines = fixtureLines("demo.jsonl");
    const first = render(<Probe id="s1" onStatus={onStatus} />);
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.caughtUp();
      for (const line of lines.slice(0, 5)) es.emit("flow", line);
    });
    // A live batch still queued at unmount: dropped, streamed again by the
    // next mount.
    first.unmount();
    expect(onStatus).not.toHaveBeenCalled();

    render(<Probe id="s1" onStatus={onStatus} />);
    const again = FakeEventSource.last();
    expect(again.url).toBe("/api/sessions/s1/events");
    act(() => {
      again.open();
      for (const line of lines.slice(0, 5)) again.emit("flow", line);
      again.caughtUp(5);
    });
    expect(onStatus).toHaveBeenCalledTimes(1);
    expect(onStatus).toHaveBeenCalledWith("working");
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

  it("keeps the preview over a read-back at the log's start, then shows the read-back", () => {
    vi.useFakeTimers();
    try {
      const start = foldEvents({
        ...stateOf(turn(1, "the first answer", "t-1")),
        replayTo: 5001,
      });
      const { rerender } = render(
        <Timeline
          sessionId="s1"
          folded={start}
          working={false}
          preview={preview}
        />,
      );
      // The reveal's longest wait passes: the read-back is still at its start.
      act(() => vi.advanceTimersByTime(10_000));
      expect(screen.getByText("the last answer")).toBeInTheDocument();
      expect(screen.queryByText("the first answer")).toBeNull();
      // The read-back holds the page's end (the hook drops the preview): the
      // view stays shown, no hidden gap until the stream's caught_up.
      const all = foldEvents({
        ...stateOf([...turn(1, "the first answer", "t-1"), ...tailEvents]),
        replayTo: 5001,
      });
      rerender(<Timeline sessionId="s1" folded={all} working={false} />);
      expect(screen.getByText("the first answer")).toBeInTheDocument();
      expect(screen.getByRole("log")).not.toHaveClass("tl-pending");
      expect(screen.queryByText(en.timeline.previewEarlier)).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows the preview's waiting card, open to answer", () => {
    const asking = foldEvents({
      ...stateOf([
        mk("turn.started", {}, { seq: 5000, turn: "t-9" }),
        mk(
          "plan.proposed",
          { requestId: "p", plan: "1. Release" },
          { seq: 5001, turn: "t-9" },
        ),
        mk("session.status", { status: "plan" }, { seq: 5002, turn: "t-9" }),
      ]),
    });
    const reading = foldEvents({
      ...emptyStream,
      replayTo: 5002,
      reading: true,
    });
    render(
      <Timeline
        sessionId="s1"
        folded={reading}
        working={false}
        preview={asking}
        modes={["plan", "auto"]}
        modeCap="plan"
      />,
    );
    const card = row("plan:p");
    expect(card).toHaveTextContent("Release");
    const buttons = within(card).getAllByRole("button");
    expect(buttons.length).toBeGreaterThan(0);
    for (const b of buttons) expect(b).toBeEnabled();
  });

  it("shows the working row of the preview's open turn", () => {
    const open = foldEvents({
      ...stateOf([mk("turn.started", {}, { seq: 5000, turn: "t-9" })]),
      lastSeq: 5000,
    });
    const reading = foldEvents({
      ...emptyStream,
      replayTo: 5001,
      reading: true,
    });
    render(<Timeline sessionId="s1" folded={reading} working preview={open} />);
    expect(document.querySelector(".tl-pending")).toBeNull();
    expect(screen.getByRole("log").textContent).toMatch(/Working|Thinking/);
  });

  it("shows nothing of the read-back without a preview, as before", () => {
    const reading = foldEvents({
      ...emptyStream,
      replayTo: 5001,
      reading: true,
    });
    render(<Timeline sessionId="s1" folded={reading} working={false} />);
    expect(screen.getByRole("log")).toHaveClass("tl-pending");
    expect(screen.queryByText(en.timeline.previewEarlier)).toBeNull();
  });
});
