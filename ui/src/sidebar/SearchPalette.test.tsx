import { act, fireEvent, render, screen } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import { SearchPalette } from "./SearchPalette";
import { Sidebar } from "./Sidebar";

function s(
  id: string,
  title: string,
  at: string,
  over: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    projectId: "p1",
    title,
    titlePending: false,
    provider: "claude",
    model: "m",
    mode: "auto",
    status: "idle",
    unseen: false,
    repos: [],
    branch: `flow/${id}`,
    backgroundTasks: 0,
    lastActivityAt: at,
    createdAt: at,
    ...over,
  };
}

const project = (id: string, name: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt: "2026-11-01T00:00:00Z",
  defaultModel: "",
  mcpServerIds: [],
});
const projects = [project("p1", "riptide"), project("p2", "harbor")];

const sessions = [
  s("a", "Fix flaky migration test", "2026-11-26T10:00:00Z", {
    status: "approval",
  }),
  s("b", "Persist sidebar width", "2026-11-27T10:00:00Z", {
    projectId: "p2",
  }),
  s("c", "Tidy imports", "2026-11-20T10:00:00Z", { branch: "fix/migration" }),
];

function palette(over: Partial<Parameters<typeof SearchPalette>[0]> = {}) {
  const onSelect = vi.fn();
  const onClose = vi.fn();
  render(
    <SearchPalette
      sessions={sessions}
      projects={projects}
      onSelect={onSelect}
      onClose={onClose}
      {...over}
    />,
  );
  return { onSelect, onClose };
}

const input = () => screen.getByRole("combobox", { name: "Search sessions" });
const options = () => screen.queryAllByRole("option");
const titles = () =>
  options().map((o) => o.querySelector(".pal-title")?.textContent);

describe("SearchPalette", () => {
  it("is a modal dialog with the recent sessions first", () => {
    palette();
    const dialog = screen.getByRole("dialog", { name: "Search sessions" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(input()).toHaveFocus();
    expect(titles()).toEqual([
      "Persist sidebar width",
      "Fix flaky migration test",
      "Tidy imports",
    ]);
    expect(options()[0]).toHaveAttribute("aria-selected", "true");
  });

  it("shows a session's status without its agent", () => {
    palette();
    const right = options()[1].querySelector(".pal-right") as HTMLElement;
    expect(right).toHaveTextContent("Approval");
    expect(screen.getByRole("dialog").querySelector(".prov")).toBeNull();
  });

  it("filters by every term and puts title matches first", () => {
    palette();
    fireEvent.change(input(), { target: { value: "MIGRATION" } });
    expect(titles()).toEqual(["Fix flaky migration test", "Tidy imports"]);
    fireEvent.change(input(), { target: { value: "harbor nothing" } });
    expect(options()).toHaveLength(0);
    expect(screen.getByRole("status")).toHaveTextContent("No session matches.");
  });

  it("finds projects to start a session in", () => {
    const onNewSession = vi.fn();
    const { onClose, onSelect } = palette({ onNewSession });
    fireEvent.change(input(), { target: { value: "harbor" } });
    expect(options()[1]).toHaveAccessibleName("New session in harbor");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onNewSession).toHaveBeenCalledWith("p2");
    expect(onSelect).not.toHaveBeenCalled();
    expect(onClose).toHaveBeenCalled();
  });

  it("moves with the arrows, wraps, and opens with Enter", () => {
    const { onSelect, onClose } = palette();
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    expect(options()[2]).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onSelect).toHaveBeenCalledWith("a");
    expect(onClose).toHaveBeenCalled();
  });

  it("opens nothing on an Enter that confirms an input method's candidate", () => {
    const { onSelect } = palette();
    fireEvent.keyDown(input(), { key: "Enter", keyCode: 229 });
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("closes on Escape and on a click beside it, not inside", () => {
    const { onClose } = palette();
    const click = (el: Element) => {
      fireEvent.pointerDown(el);
      fireEvent.pointerUp(el);
      fireEvent.click(el);
    };
    click(screen.getByRole("dialog"));
    expect(onClose).not.toHaveBeenCalled();
    click(screen.getByRole("dialog").parentElement!);
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(input(), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});

describe("SearchPalette archived", () => {
  afterEach(() => vi.unstubAllGlobals());

  const gone = (id: string, title: string) =>
    s(id, title, "2026-11-10T10:00:00Z", {
      archivedAt: "2026-11-12T09:30:00Z",
      status: "done",
    });

  // Lets the archived list's answer land.
  const settle = () => act(() => Promise.resolve());

  it("lists archived matches after the sessions and opens the archived page at one", async () => {
    const calls = routeFetch({
      "GET /api/sessions": json(200, {
        items: [gone("x", "Old migration rewrite")],
      }),
    });
    const onOpenArchived = vi.fn();
    const { onClose } = palette({ onOpenArchived });
    await settle();
    // Without a query the archived sessions are not even asked for.
    expect(calls).toHaveLength(0);

    fireEvent.change(input(), { target: { value: "migration" } });
    await settle();
    expect(calls.map((c) => c.url)).toEqual([
      "/api/sessions?archived=true&course=false",
    ]);
    expect(titles()).toEqual([
      "Fix flaky migration test",
      "Tidy imports",
      "Old migration rewrite",
    ]);
    fireEvent.click(options()[2]);
    expect(onOpenArchived).toHaveBeenCalledWith("migration", "x");
    expect(onClose).toHaveBeenCalled();
  });

  it("keeps the active option when the archived matches arrive", async () => {
    let answer: (r: Response) => void = () => {};
    routeFetch({
      "GET /api/sessions": () =>
        new Promise<Response>((r) => {
          answer = r;
        }) as unknown as Response,
    });
    const onNewSession = vi.fn();
    const onOpenArchived = vi.fn();
    palette({ onOpenArchived, onNewSession });
    fireEvent.change(input(), { target: { value: "harbor" } });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    // The harbor project is active, then the archived match lands above it.
    await act(async () => {
      answer(json(200, { items: [gone("x", "harbor notes")] }));
    });
    await settle();
    expect(options()).toHaveLength(3);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onNewSession).toHaveBeenCalledWith("p2");
    expect(onOpenArchived).not.toHaveBeenCalled();
  });
});

describe("Sidebar search", () => {
  it("opens from the button and gives focus back to it", () => {
    const onSelect = vi.fn();
    render(
      <Sidebar
        sessions={sessions}
        projects={projects}
        onSelect={onSelect}
        loaded
        error={null}
      />,
    );
    const button = screen.getByRole("button", { name: "Search sessions" });
    button.focus();
    fireEvent.click(button);
    expect(input()).toHaveFocus();
    fireEvent.change(input(), { target: { value: "tidy" } });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onSelect).toHaveBeenCalledWith("c");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(button).toHaveFocus();
  });
});
