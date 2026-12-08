import { fireEvent, render, screen, within } from "@testing-library/react";

import type { FileChange } from "../contract/events.gen";
import { formatNumber } from "../i18n/format";
import { resources } from "../i18n/resources";
import {
  ChildReportedCard,
  ChildStartedCard,
  FilesCard,
  UserMessage,
  WorkingIndicator,
} from "./Cards";
import type {
  ChildReportedItem,
  ChildStartedItem,
  FilesItem,
  UserItem,
} from "./fold";
import { MainSession } from "./SessionLink";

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

function open(head: HTMLElement): HTMLElement {
  fireEvent.click(head);
  return document.querySelector(".flist") as HTMLElement;
}

describe("FilesCard", () => {
  it("counts the list when the event has no totals", () => {
    render(<FilesCard item={item()} />);
    const head = screen.getByRole("button", { name: /3 files changed/ });
    expect(head).toHaveTextContent("+6 −3");
    const list = open(head);
    const entries = within(list).getAllByRole("listitem");
    expect(entries).toHaveLength(3);
    expect(entries[2]).toHaveTextContent("c.go+2 −1");
  });

  it("shows the turn's totals and how many files the list leaves out", () => {
    render(
      <FilesCard
        item={item({ totalFiles: 5_000, added: 90_000, removed: 1_234 })}
      />,
    );
    const head = screen.getByRole("button", {
      name: new RegExp(`${formatNumber(5_000)} files changed`),
    });
    expect(head).toHaveTextContent(
      `+${formatNumber(90_000)} −${formatNumber(1_234)}`,
    );
    const list = open(head);
    const entries = within(list).getAllByRole("listitem");
    expect(entries).toHaveLength(4);
    const more = entries[3];
    expect(more).toHaveClass("card-sub");
    expect(more).toHaveTextContent(`and ${formatNumber(5_000 - 3)} more files`);
    expect(more.querySelector(".counts")).toBeNull();
  });

  it("shows no extra line for totals over a complete list", () => {
    render(<FilesCard item={item({ added: 10, removed: 5 })} />);
    const head = screen.getByRole("button", { name: /3 files changed/ });
    expect(head).toHaveTextContent("+10 −5");
    const list = open(head);
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);
    expect(list).not.toHaveTextContent(/more file/);
  });

  it("shows no counts for files without lines", () => {
    const png: FileChange = {
      path: ".shots/a.png",
      change: "added",
      added: 0,
      removed: 0,
    };
    const { unmount } = render(
      <FilesCard item={item({ files: [png, file("b.go")] })} />,
    );
    let head = screen.getByRole("button", { name: /2 files changed/ });
    expect(head).toHaveTextContent("+2 −1");
    let entries = within(open(head)).getAllByRole("listitem");
    expect(entries[0]).toHaveTextContent(".shots/a.png");
    expect(entries[0]).not.toHaveTextContent(/\+0|−0/);
    expect(entries[0].querySelector(".counts")).toBeNull();
    expect(entries[1]).toHaveTextContent("b.go+2 −1");
    unmount();

    render(<FilesCard item={item({ files: [png] })} />);
    head = screen.getByRole("button", { name: /1 file changed/ });
    expect(head).not.toHaveTextContent(/\+0|−0/);
    expect(head.querySelector(".counts")).toBeNull();
    entries = within(open(head)).getAllByRole("listitem");
    expect(entries[0]).not.toHaveTextContent(/\+0|−0/);
    expect(entries[0].querySelector(".counts")).toBeNull();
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

  it("renders a message without images as before", () => {
    const { container } = render(<UserMessage item={user()} sessionId="s1" />);
    expect(container.innerHTML).toBe(
      '<div class="u-msg"><div class="bubble">Look at this</div>' +
        '<div class="u-meta">13:00</div></div>',
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });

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

  it("shows only the names without a session", () => {
    render(
      <UserMessage
        item={user({
          attachments: [
            { id: "a", name: "a.png", mediaType: "image/png", size: 1 },
          ],
        })}
      />,
    );
    expect(screen.getByText("a.png")).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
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

  it("keeps the sender line plain without a sending session", () => {
    render(
      <UserMessage item={user({ origin: "parent_session" })} sessionId="s1" />,
    );
    expect(screen.getByText(en.timeline.fromParent)).toBeInTheDocument();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("links another session's message to that session", () => {
    render(
      <UserMessage
        item={user({ origin: "peer_session", fromSession: "o1" })}
        sessionId="s1"
      />,
    );
    const link = screen.getByRole("link", { name: en.timeline.fromPeer });
    expect(link).toHaveAttribute("href", "/session/o1");
    expect(link.parentElement).toHaveClass("u-from");
  });

  it("keeps another session's line plain without a sending session", () => {
    render(
      <UserMessage item={user({ origin: "peer_session" })} sessionId="s1" />,
    );
    expect(screen.getByText(en.timeline.fromPeer)).toHaveClass("u-from");
    expect(screen.queryByRole("link")).toBeNull();
  });

  const markdown = "# Title\n\n- first\n- run `make`";

  it.each(["parent_session", "child_report", "peer_session"] as const)(
    "renders a %s message as Markdown",
    (origin) => {
      render(
        <UserMessage item={user({ origin, text: markdown })} sessionId="s1" />,
      );
      const heading = screen.getByRole("heading", { name: "Title" });
      expect(heading.parentElement).toHaveClass(
        "bubble",
        "answer",
        "report-body",
      );
      expect(
        screen.getAllByRole("listitem").map((li) => li.textContent),
      ).toEqual(["first", "run make"]);
      expect(screen.getByText("make").tagName).toBe("CODE");
    },
  );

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
});

describe("ChildStartedCard", () => {
  it("links the started session and names its mode and repos", () => {
    const { container } = render(
      <ChildStartedCard
        item={{
          type: "child-started",
          key: "child-started:1",
          session: "c1",
          title: "Update loom",
          repos: ["dev/loom", "dev/toolkit"],
          mode: "accept_edits",
        }}
      />,
    );
    expect(container.querySelector(".card-h")).toHaveTextContent(
      `${en.timeline.childStarted}Update loom`,
    );
    const link = screen.getByRole("link", { name: "Update loom" });
    expect(link).toHaveAttribute("href", "/session/c1");
    expect(link).toHaveClass("card-title");
    expect(container.querySelector(".card-sub")).toHaveTextContent(
      `${en.composer.modeAcceptEdits} · dev/loom · dev/toolkit`,
    );
    // Label and title go together; each part of the line below stays whole.
    const lead = container.querySelector(".child-lead");
    expect(lead).toHaveTextContent(`${en.timeline.childStarted}Update loom`);
    expect(lead).toContainElement(link);
    expect(
      [...container.querySelectorAll(".child-part")].map((p) => p.textContent),
    ).toEqual([en.composer.modeAcceptEdits, "dev/loom", "dev/toolkit"]);
  });

  it("leaves the line out without mode and repos", () => {
    const { container } = render(
      <ChildStartedCard
        item={{
          type: "child-started",
          key: "child-started:1",
          session: "c1",
          title: "Update loom",
          repos: [],
          mode: "unknown" as ChildStartedItem["mode"],
        }}
      />,
    );
    expect(container.querySelector(".card-sub")).toBeNull();
  });
});

describe("a child no longer listed", () => {
  it("is plain text in its cards", () => {
    render(
      <MainSession.Provider value={() => undefined}>
        <ChildStartedCard
          item={{
            type: "child-started",
            key: "child-started:1",
            session: "c1",
            title: "Started one",
            repos: [],
            mode: "ask",
          }}
        />
        <ChildReportedCard
          item={{
            type: "child-reported",
            key: "child-reported:2",
            session: "c1",
            title: "Reported one",
            outcome: "done",
          }}
        />
      </MainSession.Provider>,
    );
    expect(screen.getByText("Started one")).toHaveClass("card-title");
    expect(screen.getByText("Reported one")).toHaveClass("card-title");
    expect(screen.queryByRole("link")).toBeNull();
  });
});

describe("ChildReportedCard", () => {
  const reported = (
    over: Partial<ChildReportedItem> = {},
  ): ChildReportedItem => ({
    type: "child-reported",
    key: "child-reported:2",
    session: "c1",
    outcome: "done",
    ...over,
  });

  it("shows the outcome, links the session and renders the summary", () => {
    const { container } = render(
      <ChildReportedCard
        item={reported({ title: "Update loom", summary: "All **green**." })}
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

  it("renders the summary's blocks with the answer's styles", () => {
    const { container } = render(
      <ChildReportedCard
        item={reported({
          summary: "# Done\n\nFixed it.\n\n- one\n- two\n\n1. first\n2. second",
        })}
      />,
    );
    const body = container.querySelector(".card-b");
    expect(body).toHaveClass("answer", "report-body");
    expect(body?.querySelector("h3")).toHaveTextContent("Done");
    expect(body?.querySelector("p")).toHaveTextContent("Fixed it.");
    expect(body?.querySelectorAll("ul > li")).toHaveLength(2);
    expect(body?.querySelectorAll("ol > li")).toHaveLength(2);
  });

  it("has no body without a summary and names an untitled session", () => {
    const { container } = render(
      <ChildReportedCard item={reported({ outcome: "failed" })} />,
    );
    expect(screen.getByText(en.timeline.reportOutcome.failed)).toHaveClass(
      "st-failed",
    );
    expect(
      screen.getByRole("link", { name: en.timeline.startedSession }),
    ).toHaveAttribute("href", "/session/c1");
    expect(container.querySelector(".card-b")).toBeNull();
  });

  it("labels another session's reply", () => {
    render(
      <ChildReportedCard
        item={reported({ peer: true, title: "Remove helpers" })}
      />,
    );
    expect(screen.getByText(en.timeline.peerReplied)).toBeInTheDocument();
    expect(screen.queryByText(en.timeline.childReported)).toBeNull();
    expect(screen.getByText(en.timeline.reportOutcome.done)).toHaveClass(
      "st-done",
    );
    expect(
      screen.getByRole("link", { name: "Remove helpers" }),
    ).toHaveAttribute("href", "/session/c1");
  });

  it("names an untitled session that replied", () => {
    render(<ChildReportedCard item={reported({ peer: true })} />);
    expect(
      screen.getByRole("link", { name: en.timeline.otherSession }),
    ).toHaveAttribute("href", "/session/c1");
  });

  it("marks a report that needs the owner", () => {
    render(<ChildReportedCard item={reported({ outcome: "needs_user" })} />);
    expect(screen.getByText(en.timeline.reportOutcome.needs_user)).toHaveClass(
      "st-question",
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

  it("falls back to the plain line without a count, and says working in a turn", () => {
    const { rerender } = render(<WorkingIndicator late />);
    expect(screen.getByText(en.timeline.workingLate)).toBeVisible();
    rerender(<WorkingIndicator lateCount={2} />);
    expect(screen.getByText(en.timeline.workingNow)).toBeVisible();
  });
});
