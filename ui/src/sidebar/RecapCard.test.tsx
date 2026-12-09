import { act, fireEvent, render, screen } from "@testing-library/react";
import { useEffect } from "react";

import type { SessionSummary } from "../api/types.gen";
import { RECAP_CARD_DELAY, useRecapCard } from "./RecapCard";

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "a",
  projectId: "p",
  title: "First",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-05T08:00:00Z",
  createdAt: "2026-12-04T08:00:00Z",
  ...over,
});

const first = s({
  recap: "What the first did.",
  recapAt: "2026-12-05T08:21:00Z",
});
const second = s({ id: "b", title: "Second" });

let api: ReturnType<typeof useRecapCard>;
const keep = (a: typeof api) => {
  api = a;
};

// Harness: two rows in a scroller (a .sidebar with inSidebar), the hook's
// card, and its api for the test to drive.
function Harness({
  enabled = true,
  rows = ["a", "b"],
  sessions = [first, second],
  inSidebar = false,
}: {
  enabled?: boolean;
  rows?: string[];
  sessions?: SessionSummary[];
  inSidebar?: boolean;
}) {
  const hook = useRecapCard(enabled, sessions);
  useEffect(() => keep(hook));
  return (
    <>
      <div data-testid="list" className={inSidebar ? "sidebar" : undefined}>
        {rows.map((id) => (
          <button key={id} type="button" data-testid={id}>
            {id}
          </button>
        ))}
      </div>
      <div data-testid="elsewhere" />
      {hook.card}
    </>
  );
}

const row = (id: string) => screen.getByTestId(id);
const card = () => document.querySelector<HTMLElement>(".recap-card");
const wait = (ms = RECAP_CARD_DELAY) => act(() => vi.advanceTimersByTime(ms));

describe("useRecapCard", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("shows the card beside the row after the delay", () => {
    render(<Harness />);
    vi.spyOn(row("a"), "getBoundingClientRect").mockReturnValue({
      right: 300,
      top: 120,
    } as DOMRect);
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY - 1);
    expect(card()).toBeNull();
    expect(api.describedBy("a")).toBeUndefined();
    wait(1);
    const c = card()!;
    expect(c).toHaveAttribute("role", "tooltip");
    expect(c.parentElement).toBe(document.body);
    expect(c.querySelector(".rc-title")).toHaveTextContent("First");
    expect(c.querySelector(".rc-text")).toHaveTextContent(
      "What the first did.",
    );
    expect(c.querySelector(".rc-meta")).toHaveTextContent(
      "Updated 05.12.2026, 09:21",
    );
    // Outside a sidebar: beside the row itself.
    expect(c.style.left).toBe("306px");
    expect(c.style.top).toBe("120px");
    expect(c.style.maxWidth).toBe("calc(-314px + 100vw)");
    expect(api.describedBy("a")).toBe(c.id);
    expect(api.describedBy("b")).toBeUndefined();

    // A second show for the same session changes nothing.
    act(() => api.show(first, row("a")));
    expect(card()).not.toBeNull();
    act(() => api.hide());
    expect(card()).toBeNull();
  });

  it("stands beside the sidebar, not the row", () => {
    render(<Harness inSidebar />);
    vi.spyOn(
      screen.getByTestId("list"),
      "getBoundingClientRect",
    ).mockReturnValue({ right: 360, top: 0 } as DOMRect);
    vi.spyOn(row("a"), "getBoundingClientRect").mockReturnValue({
      right: 340,
      top: 200,
    } as DOMRect);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()!.style.left).toBe("366px");
    expect(card()!.style.top).toBe("200px");
  });

  it("names the project in the rail; title only without a recap", () => {
    render(<Harness />);
    act(() => api.show(second, row("b"), "alpha"));
    wait();
    expect(card()).toHaveTextContent(/^alpha: Second$/);
    expect(card()!.querySelector(".rc-text")).toBeNull();
    expect(card()!.querySelector(".rc-meta")).toBeNull();
    // A full row (no project) shows the title already: no recap, no card.
    act(() => api.hide());
    act(() => api.show(second, row("b")));
    wait();
    expect(card()).toBeNull();
  });

  it("shows the current summary and goes with its session", () => {
    const remove = vi.spyOn(window, "removeEventListener");
    const { rerender } = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()).toHaveTextContent("What the first did.");
    rerender(
      <Harness sessions={[{ ...first, recap: "Now it did more." }, second]} />,
    );
    expect(card()!.querySelector(".rc-text")).toHaveTextContent(
      "Now it did more.",
    );
    // The recap emptied: a full row shows no card, and it stays gone when
    // the recap is back.
    rerender(<Harness sessions={[{ ...first, recap: "" }, second]} />);
    expect(card()).toBeNull();
    expect(api.describedBy("a")).toBeUndefined();
    rerender(<Harness />);
    expect(card()).toBeNull();
    act(() => api.show(first, row("a")));
    wait();
    expect(card()).not.toBeNull();
    // Gone from the list: no card, and its listeners went with it.
    remove.mockClear();
    rerender(<Harness sessions={[second]} />);
    expect(card()).toBeNull();
    expect(remove.mock.calls.map((c) => c[0])).toEqual(
      expect.arrayContaining(["keydown", "scroll", "mousedown"]),
    );
  });

  it("cancels on hide before the delay", () => {
    render(<Harness />);
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY / 2);
    act(() => api.hide());
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
  });

  it("restarts for another session and shows only that one", () => {
    render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()).toHaveTextContent("First");
    act(() => api.show(second, row("b"), "alpha"));
    expect(card()).toBeNull();
    wait(RECAP_CARD_DELAY - 1);
    expect(card()).toBeNull();
    wait(1);
    expect(card()).toHaveTextContent("Second");
    expect(card()).not.toHaveTextContent("First");
  });

  it("goes on Escape, a scroll that moves the row and a press", () => {
    render(<Harness />);
    const open = () => {
      act(() => api.show(first, row("a")));
      wait();
      expect(card()).not.toBeNull();
    };
    open();
    fireEvent.keyDown(window, { key: "Enter" });
    expect(card()).not.toBeNull();
    fireEvent.keyDown(window, { key: "Escape" });
    expect(card()).toBeNull();
    open();
    // Another scroller (the timeline following new output): the card stays.
    fireEvent.scroll(screen.getByTestId("elsewhere"));
    fireEvent.scroll(row("b"));
    expect(card()).not.toBeNull();
    // The row's own scroller, or the page: it goes.
    fireEvent.scroll(screen.getByTestId("list"));
    expect(card()).toBeNull();
    open();
    fireEvent.scroll(document);
    expect(card()).toBeNull();
    open();
    fireEvent.mouseDown(document.body);
    expect(card()).toBeNull();
    // The listeners went with the card.
    const remove = vi.spyOn(window, "removeEventListener");
    fireEvent.mouseDown(document.body);
    expect(remove).not.toHaveBeenCalled();
  });

  it("stays inside the viewport at the bottom", () => {
    render(<Harness />);
    vi.spyOn(row("a"), "getBoundingClientRect").mockReturnValue({
      right: 300,
      top: window.innerHeight - 20,
    } as DOMRect);
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(100);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()!.style.top).toBe(`${window.innerHeight - 108}px`);
  });

  it("stays inside the viewport at the top", () => {
    render(<Harness />);
    vi.spyOn(row("a"), "getBoundingClientRect").mockReturnValue({
      right: 300,
      top: -40,
    } as DOMRect);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()!.style.top).toBe("8px");
  });

  it("never shows when disabled", () => {
    render(<Harness enabled={false} />);
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
  });

  it("goes when its row leaves the list, armed or shown", async () => {
    const { rerender } = render(<Harness />);
    act(() => api.show(first, row("a")));
    rerender(<Harness rows={["b"]} />);
    wait();
    expect(card()).toBeNull();
    // Armed again for the same session: the earlier timer did not keep it.
    rerender(<Harness rows={["a", "b"]} />);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()).not.toBeNull();
    // Another row going leaves it; its own row going takes it.
    rerender(<Harness rows={["a"]} />);
    await act(async () => {});
    expect(card()).not.toBeNull();
    rerender(<Harness rows={[]} />);
    await act(async () => {});
    expect(card()).toBeNull();
  });

  it("stays gone when a shown session is back in the list", () => {
    const { rerender } = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    expect(card()).not.toBeNull();
    rerender(<Harness sessions={[second]} />);
    expect(card()).toBeNull();
    rerender(<Harness />);
    expect(card()).toBeNull();
    expect(api.describedBy("a")).toBeUndefined();
    expect(vi.getTimerCount()).toBe(0);
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
    // A new show for it starts over.
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY - 1);
    expect(card()).toBeNull();
    wait(1);
    expect(card()).toHaveTextContent("What the first did.");
    expect(api.describedBy("a")).toBe(card()!.id);
  });

  it("drops an armed session that leaves the list", () => {
    const { rerender } = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY / 2);
    rerender(<Harness sessions={[second]} />);
    expect(vi.getTimerCount()).toBe(0);
    rerender(<Harness />);
    expect(vi.getTimerCount()).toBe(0);
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY - 1);
    expect(card()).toBeNull();
    wait(1);
    expect(card()).toHaveTextContent("What the first did.");
  });

  it("drops an armed rail session that leaves the list", () => {
    const { rerender } = render(<Harness />);
    act(() => api.show(second, row("b"), "alpha"));
    rerender(<Harness sessions={[first]} />);
    expect(vi.getTimerCount()).toBe(0);
    rerender(<Harness />);
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
    act(() => api.show(second, row("b"), "alpha"));
    wait();
    expect(card()).toHaveTextContent(/^alpha: Second$/);
  });

  it("clears its timer and listeners on unmount", () => {
    const clear = vi.spyOn(window, "clearTimeout");
    const remove = vi.spyOn(window, "removeEventListener");
    const view = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    act(() => api.show(second, row("b")));
    view.unmount();
    expect(clear).toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);

    const again = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    remove.mockClear();
    again.unmount();
    const types = remove.mock.calls.map((c) => c[0]);
    expect(types).toEqual(
      expect.arrayContaining(["keydown", "scroll", "mousedown"]),
    );
  });
});
