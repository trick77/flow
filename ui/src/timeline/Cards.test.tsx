import { fireEvent, render, screen, within } from "@testing-library/react";

import type { FileChange } from "../contract/events.gen";
import { formatNumber } from "../i18n/format";
import { FilesCard, UserMessage } from "./Cards";
import type { FilesItem, UserItem } from "./fold";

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
});
