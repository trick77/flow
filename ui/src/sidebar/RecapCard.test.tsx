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

// Harness: two rows, the hook's card, and its api for the test to drive.
function Harness({
  sessions = [first, second],
}: {
  sessions?: SessionSummary[];
}) {
  const hook = useRecapCard(true, sessions);
  useEffect(() => keep(hook));
  return (
    <>
      {["a", "b"].map((id) => (
        <button key={id} type="button" data-testid={id}>
          {id}
        </button>
      ))}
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

  it("shows the card after the delay and goes on Escape", () => {
    render(<Harness />);
    act(() => api.show(first, row("a")));
    wait(RECAP_CARD_DELAY - 1);
    expect(card()).toBeNull();
    wait(1);
    const c = card()!;
    expect(c).toHaveAttribute("role", "tooltip");
    expect(c.querySelector(".rc-text")).toHaveTextContent(
      "What the first did.",
    );
    expect(api.describedBy("a")).toBe(c.id);
    fireEvent.keyDown(window, { key: "Escape" });
    expect(card()).toBeNull();
  });

  it("restarts for another session and shows only that one", () => {
    render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    act(() => api.show(second, row("b"), "alpha"));
    expect(card()).toBeNull();
    wait();
    expect(card()).toHaveTextContent(/^alpha: Second$/);
  });

  it("goes with its session and stays gone when it is back", () => {
    const { rerender } = render(<Harness />);
    act(() => api.show(first, row("a")));
    wait();
    rerender(<Harness sessions={[second]} />);
    expect(card()).toBeNull();
    rerender(<Harness />);
    wait(RECAP_CARD_DELAY * 2);
    expect(card()).toBeNull();
  });
});
