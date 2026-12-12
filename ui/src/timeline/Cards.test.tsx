import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import type { FileChange } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import {
  ChildReportedCard,
  ChildStartedCard,
  FilesCard,
  UserMessage,
  WorkingIndicator,
} from "./Cards";
import type { FilesItem, UserItem } from "./fold";
import { OpenDiff } from "./OpenDiff";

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
          mode: "auto",
        }}
      />,
    );
    const link = screen.getByRole("link", { name: "Update loom" });
    expect(link).toHaveAttribute("href", "/session/c1");
    expect(container.querySelector(".card-sub")).toHaveTextContent(
      `${en.composer.modeAuto} · dev/loom · dev/toolkit`,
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
});

describe("WorkingIndicator", () => {
  it("names how many background tasks run after the turn", () => {
    const { rerender } = render(<WorkingIndicator late lateCount={1} />);
    expect(screen.getByText("1 task runs in the background")).toBeVisible();
    rerender(<WorkingIndicator late lateCount={3} />);
    expect(screen.getByText("3 tasks run in the background")).toBeVisible();
  });
});
