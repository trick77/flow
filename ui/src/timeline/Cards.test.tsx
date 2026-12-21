import { act, fireEvent, render, screen } from "@testing-library/react";
import type { ComponentProps, ReactNode } from "react";

import type { FileChange } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import {
  AssistantText,
  ChildReportedCard,
  ChildStartedCard,
  FilesCard,
  UserMessage,
  WorkingIndicator,
} from "./Cards";
import { formatTime } from "../i18n/format";
import type { FilesItem, TextItem, UserItem } from "./fold";
import { OpenDiff } from "./OpenDiff";
import { OpenSession } from "./SessionLink";

const en = resources.en;

const file = (path: string): FileChange => ({
  path,
  change: "modified",
  added: 2,
  removed: 1,
});

function item(over: Partial<FilesItem> = {}): FilesItem {
  return {
    type: "files",
    key: "files:1",
    repo: "dev/riptide",
    files: [file("a.go"), file("b.go"), file("c.go")],
    ...over,
  };
}

function withDiff(
  ui: ReactNode,
  open: (repo: string, card: HTMLElement) => void = () => {},
) {
  return render(<OpenDiff.Provider value={open}>{ui}</OpenDiff.Provider>);
}

describe("FilesCard", () => {
  it("counts the list when the event has no totals", () => {
    withDiff(<FilesCard item={item()} />);
    const head = screen.getByRole("button", { name: /3 files changed/ });
    expect(head).toHaveTextContent("+6 −3");
  });

  it("opens the diff panel on its repository", () => {
    const open = vi.fn();
    withDiff(<FilesCard item={item()} />, open);
    const head = screen.getByRole("button", { name: /3 files changed/ });
    expect(head).toHaveAttribute("title", en.timeline.filesShowDiff);
    fireEvent.click(head);
    expect(open).toHaveBeenCalledExactlyOnceWith("dev/riptide", head);
  });
});

describe("AssistantText", () => {
  const text = (over: Partial<TextItem> = {}): TextItem => ({
    type: "text",
    key: "text:b",
    text: "Done.",
    live: false,
    ts: "2026-11-26T12:05:00Z",
    ...over,
  });

  it("shows the time under the turn's last answer", () => {
    const { container } = render(
      <AssistantText item={text({ endsTurn: true })} />,
    );
    expect(container.querySelector(".a-meta")).toHaveTextContent(
      formatTime(new Date("2026-11-26T12:05:00Z")),
    );
  });

  it("shows none under an answer within the turn", () => {
    const { container } = render(<AssistantText item={text()} />);
    expect(container.querySelector(".answer")).toHaveTextContent("Done.");
    expect(container.querySelector(".a-meta")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  describe("copied and read aloud", () => {
    const answer = "**Done.** See `main.go`:\n\n```go\nfunc main() {}\n```";
    let synth: {
      speaking: boolean;
      speak: ReturnType<typeof vi.fn>;
      cancel: ReturnType<typeof vi.fn>;
    };
    let spoken: {
      text: string;
      lang: string;
      end: () => void;
      error: () => void;
    }[];
    beforeEach(() => {
      spoken = [];
      synth = {
        speaking: false,
        speak: vi.fn((u: (typeof spoken)[number]) => {
          synth.speaking = true;
          spoken.push(u);
        }),
        cancel: vi.fn(() => {
          synth.speaking = false;
        }),
      };
      class Utterance {
        end = () => {};
        error = () => {};
        lang = "";
        constructor(public text: string) {}
        addEventListener(type: string, fn: () => void) {
          if (type === "end") this.end = fn;
          if (type === "error") this.error = fn;
        }
      }
      vi.stubGlobal("speechSynthesis", synth);
      vi.stubGlobal("SpeechSynthesisUtterance", Utterance);
    });
    afterEach(() => vi.unstubAllGlobals());

    it("copies the answer's markdown", async () => {
      const writeText = vi.fn(() => Promise.resolve());
      vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
      render(<AssistantText item={text({ endsTurn: true, text: answer })} />);
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: en.timeline.copyAnswer }),
        );
      });
      expect(writeText).toHaveBeenCalledWith(answer);
      expect(
        screen.getAllByRole("button", { name: en.timeline.codeCopied }),
      ).toHaveLength(1);
    });

    it("reads the answer without its code, a second click stops", () => {
      render(<AssistantText item={text({ endsTurn: true, text: answer })} />);
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      );
      expect(spoken.map((u) => u.text)).toEqual(["Done. See main.go:"]);
      const stop = screen.getByRole("button", {
        name: en.timeline.stopReading,
      });
      expect(stop).toHaveAttribute("aria-pressed", "true");
      fireEvent.click(stop);
      expect(synth.cancel).toHaveBeenCalledOnce();
      expect(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      ).toBeInTheDocument();
    });

    it("leaves another answer's narration alone", () => {
      render(
        <>
          <AssistantText item={text({ endsTurn: true, key: "text:a" })} />
          <AssistantText item={text({ endsTurn: true, key: "text:b" })} />
        </>,
      );
      const [first, second] = screen.getAllByRole("button", {
        name: en.timeline.readAloud,
      });
      fireEvent.click(first);
      fireEvent.click(second);
      expect(synth.speak).toHaveBeenCalledOnce();
      expect(synth.cancel).not.toHaveBeenCalled();
      act(() => spoken[0].end());
      expect(
        screen.getAllByRole("button", { name: en.timeline.readAloud }),
      ).toHaveLength(2);
    });

    it("stops its narration when the answer goes", () => {
      const { unmount } = render(
        <AssistantText item={text({ endsTurn: true })} />,
      );
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      );
      unmount();
      expect(synth.cancel).toHaveBeenCalledOnce();
    });

    it("offers no reading without speech synthesis", () => {
      vi.stubGlobal("speechSynthesis", undefined);
      render(<AssistantText item={text({ endsTurn: true })} />);
      expect(
        screen.getByRole("button", { name: en.timeline.copyAnswer }),
      ).toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: en.timeline.readAloud }),
      ).toBeNull();
    });

    it("offers no reading for an answer of code alone", () => {
      render(
        <AssistantText
          item={text({ endsTurn: true, text: "```go\nx := 1\n```" })}
        />,
      );
      expect(
        screen.queryByRole("button", { name: en.timeline.readAloud }),
      ).toBeNull();
    });

    it("speaks in the browser's language, not the page's", () => {
      render(<AssistantText item={text({ endsTurn: true })} />);
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      );
      expect(spoken[0].lang).toBe(navigator.language);
    });

    it("keeps the new narration when the stopped one ends late", () => {
      render(<AssistantText item={text({ endsTurn: true })} />);
      const click = (name: string) =>
        fireEvent.click(screen.getByRole("button", { name }));
      click(en.timeline.readAloud);
      click(en.timeline.stopReading);
      click(en.timeline.readAloud);
      expect(spoken).toHaveLength(2);
      // The engine reports the cancelled first utterance only now.
      act(() => spoken[0].error());
      expect(
        screen.getByRole("button", { name: en.timeline.stopReading }),
      ).toBeInTheDocument();
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.stopReading }),
      );
      expect(synth.cancel).toHaveBeenCalledTimes(2);
      expect(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      ).toBeInTheDocument();
    });

    it("stops, not restarts, when the engine fell silent without an end", () => {
      render(<AssistantText item={text({ endsTurn: true })} />);
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      );
      synth.speaking = false;
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.stopReading }),
      );
      expect(synth.speak).toHaveBeenCalledOnce();
      expect(
        screen.getByRole("button", { name: en.timeline.readAloud }),
      ).toBeInTheDocument();
    });
  });
});

describe("UserMessage", () => {
  const user = (over: Partial<UserItem> = {}): UserItem => ({
    type: "user",
    key: "msg:m:1",
    text: "Look at this",
    ts: "2026-11-26T12:00:00Z",
    origin: "user",
    ...over,
  });

  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    URL.createObjectURL = vi.fn(() => "blob:test/1");
    URL.revokeObjectURL = vi.fn();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("shows the images between the bubble and the time", async () => {
    fetchMock.mockResolvedValue(
      new Response(new Blob([new Uint8Array([1])]), { status: 200 }),
    );
    const { container } = render(
      <UserMessage
        item={user({
          attachments: [
            { id: "a", name: "a.png", mediaType: "image/png", size: 1 },
          ],
        })}
        sessionId="s1"
      />,
    );
    expect(await screen.findByRole("img", { name: "a.png" })).toHaveAttribute(
      "src",
      "blob:test/1",
    );
    const parts = Array.from(
      container.querySelector(".u-msg")?.children ?? [],
    ).map((el) => el.className);
    expect(parts).toEqual(["bubble", "u-atts", "u-meta"]);
  });

  it("copies the owner's text as written", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    render(
      <UserMessage item={user({ text: "# not a title" })} sessionId="s1" />,
    );
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.timeline.copyMessage }),
      );
    });
    expect(writeText).toHaveBeenCalledWith("# not a title");
  });

  it("links a parent's message to the parent session", () => {
    render(
      <UserMessage
        item={user({ origin: "parent_session", fromSession: "p1" })}
        sessionId="s1"
      />,
    );
    expect(
      screen.getByRole("link", { name: en.timeline.fromParent }),
    ).toHaveAttribute("href", "/session/p1");
  });

  it("links a handed-over message to its source session and renders its text", () => {
    render(
      <UserMessage
        item={user({ origin: "handoff", fromSession: "src1" })}
        sessionId="s1"
      />,
    );
    expect(
      screen.getByRole("link", { name: en.timeline.fromHandoff }),
    ).toHaveAttribute("href", "/session/src1");
    expect(screen.getByText("Look at this")).toBeInTheDocument();
  });

  const markdown = "# Title\n\n- first\n- run `make`";

  it("renders another session's message as Markdown", () => {
    render(
      <UserMessage
        item={user({ origin: "child_report", text: markdown })}
        sessionId="s1"
      />,
    );
    expect(screen.getByRole("heading", { name: "Title" })).toBeInTheDocument();
    expect(screen.getByText("make").tagName).toBe("CODE");
  });

  it("keeps the owner's own text literal", () => {
    const { container } = render(
      <UserMessage item={user({ text: markdown })} sessionId="s1" />,
    );
    const bubble = container.querySelector(".bubble");
    expect(bubble?.textContent).toBe(markdown);
    expect(bubble).not.toHaveClass("answer");
    expect(screen.queryByRole("heading")).toBeNull();
    expect(screen.queryByRole("listitem")).toBeNull();
    expect(container.querySelector("code")).toBeNull();
  });

  it("shows a line, no bubble, for a build's start with no text and no spec", () => {
    const { container } = render(
      <UserMessage item={user({ text: "" })} sessionId="s1" />,
    );
    const parts = Array.from(
      container.querySelector(".u-msg")?.children ?? [],
    ).map((el) => el.className);
    expect(parts).toEqual(["u-from", "u-meta"]);
    expect(screen.getByText(en.timeline.buildStarted)).toBeInTheDocument();
  });

  describe("from a spec", () => {
    const tl = en.timeline;
    const spec = {
      sessionId: "sp1",
      title: "Rate limits",
      version: 3,
      plan: "## Steps\n\n- add the `limits` table",
    };

    it("shows the spec alone when the owner added no text", () => {
      const { container } = render(
        <UserMessage item={user({ spec, text: "" })} sessionId="s1" />,
      );
      const parts = Array.from(
        container.querySelector(".u-msg")?.children ?? [],
      ).map((el) => el.classList[1] ?? el.className);
      expect(parts).toEqual(["u-spec", "u-meta"]);
    });

    it("shows the spec over the bubble, folded, its plan and link once unfolded", () => {
      const open = vi.fn<(id: string) => void>();
      const { container } = render(
        <OpenSession.Provider value={open}>
          <UserMessage item={user({ spec })} sessionId="s1" />
        </OpenSession.Provider>,
      );
      const head = screen.getByRole("button", { name: /Rate limits/ });
      expect(head).toHaveAttribute("aria-expanded", "false");
      expect(head.querySelector(".u-spec-t")?.textContent).toBe(
        `${tl.specCardKind}${tl.separator}Rate limits${tl.separator}v3`,
      );
      expect(head).toHaveTextContent(tl.specCardApproved);
      const parts = Array.from(
        container.querySelector(".u-msg")?.children ?? [],
      ).map((el) => el.classList[1] ?? el.className);
      expect(parts).toEqual(["u-spec", "bubble", "u-meta"]);
      expect(screen.queryByRole("heading", { name: "Steps" })).toBeNull();
      expect(screen.queryByRole("link")).toBeNull();

      fireEvent.click(head);
      expect(head).toHaveAttribute("aria-expanded", "true");
      expect(
        screen.getByRole("heading", { name: "Steps" }),
      ).toBeInTheDocument();
      expect(screen.getByText("limits").tagName).toBe("CODE");
      const link = screen.getByRole("link", { name: tl.specCardOpen });
      expect(link).toHaveAttribute("href", "/session/sp1");
      fireEvent.click(link);
      expect(open).toHaveBeenCalledWith("sp1");

      fireEvent.click(head);
      expect(screen.queryByRole("heading", { name: "Steps" })).toBeNull();
    });

    it("shows a revision sent to the build as a card of its own", () => {
      const { container } = render(
        <UserMessage
          item={user({
            spec: { ...spec, version: 4, revision: "approved" },
            text: "",
          })}
          sessionId="s1"
        />,
      );
      const parts = Array.from(
        container.querySelector(".u-msg")?.children ?? [],
      ).map((el) => el.classList[1] ?? el.className);
      expect(parts).toEqual(["u-spec", "u-meta"]);
      expect(container.querySelector(".u-spec-t")?.textContent).toBe(
        `${tl.specCardRevised}${tl.separator}Rate limits${tl.separator}v4`,
      );
    });

    it("shows a revision's start as the spec it starts from", () => {
      const { container } = render(
        <UserMessage
          item={user({ spec: { ...spec, revision: "base" } })}
          sessionId="s1"
        />,
      );
      expect(container.querySelector(".u-spec-k")?.textContent).toBe(
        tl.specCardBase,
      );
    });

    it("leaves the version out while unknown", () => {
      render(
        <UserMessage
          item={user({ spec: { ...spec, version: undefined } })}
          sessionId="s1"
        />,
      );
      expect(
        screen.getByRole("button", { name: /Rate limits/ }),
      ).not.toHaveTextContent("v3");
    });
  });
});

describe("ChildStartedCard", () => {
  const child = (
    over: Partial<ComponentProps<typeof ChildStartedCard>["item"]> = {},
  ): ComponentProps<typeof ChildStartedCard>["item"] => ({
    type: "child-started",
    key: "child-started:1",
    session: "c1",
    title: "Update loom",
    repos: ["dev/loom", "dev/toolkit"],
    mode: "auto",
    ...over,
  });

  it("links the started session and names its mode and repos", () => {
    const { container } = render(<ChildStartedCard item={child()} />);
    const link = screen.getByRole("link", { name: "Update loom" });
    expect(link).toHaveAttribute("href", "/session/c1");
    expect(container.querySelector(".card-sub")).toHaveTextContent(
      `${en.composer.modeAuto} · dev/loom · dev/toolkit`,
    );
  });

  it("labels a handed-over spec session", () => {
    render(<ChildStartedCard item={child({ kind: "spec" })} />);
    expect(screen.getByText(en.timeline.childStartedSpec)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Update loom" })).toHaveAttribute(
      "href",
      "/session/c1",
    );
  });

  it("labels a handed-over build session", () => {
    render(<ChildStartedCard item={child({ kind: "build" })} />);
    expect(screen.getByText(en.timeline.childStartedBuild)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Update loom" })).toHaveAttribute(
      "href",
      "/session/c1",
    );
  });

  it("labels a child without a kind as a started session", () => {
    render(<ChildStartedCard item={child()} />);
    expect(screen.getByText(en.timeline.childStarted)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Update loom" })).toHaveAttribute(
      "href",
      "/session/c1",
    );
  });
});

describe("ChildReportedCard", () => {
  it("shows the outcome, links the session and renders the summary", () => {
    const { container } = render(
      <ChildReportedCard
        item={{
          type: "child-reported",
          key: "child-reported:2",
          session: "c1",
          outcome: "done",
          title: "Update loom",
          summary: "All **green**.",
        }}
      />,
    );
    const badge = screen.getByText(en.timeline.reportOutcome.done);
    expect(badge).toHaveClass("status", "st-done");
    expect(screen.getByText(en.timeline.childReported)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Update loom" })).toHaveAttribute(
      "href",
      "/session/c1",
    );
    const body = container.querySelector(".card-b");
    expect(body).toHaveTextContent("All green.");
    expect(body?.querySelector("strong")).toHaveTextContent("green");
  });

  it("shows a session that needs the owner in the colour of the owner's turn", () => {
    render(
      <ChildReportedCard
        item={{
          type: "child-reported",
          key: "child-reported:3",
          session: "c1",
          outcome: "needs_user",
        }}
      />,
    );
    expect(screen.getByText(en.timeline.reportOutcome.needs_user)).toHaveClass(
      "status",
      "st-approval",
    );
  });
});

describe("WorkingIndicator", () => {
  it("names how many background tasks run after the turn", () => {
    const { rerender } = render(<WorkingIndicator late lateCount={1} />);
    expect(screen.getByText("1 task runs in the background")).toBeVisible();
    rerender(<WorkingIndicator late lateCount={3} />);
    expect(screen.getByText("3 tasks run in the background")).toBeVisible();
  });
});
