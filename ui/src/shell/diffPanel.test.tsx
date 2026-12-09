import { act, renderHook } from "@testing-library/react";

import * as api from "../api";
import { TOUCH_MS, useDiffPanel } from "./diffPanel";

vi.mock("../api", { spy: true });

interface Props {
  touches: number;
  terminalOpen: boolean;
  open: boolean;
  viewShown?: boolean;
  turnOpen?: boolean;
}

// reads counts the worktree reads: each refresh asks for one.
const reads = () => vi.mocked(api.getSession).mock.calls.length;

function mount(over: Partial<Props> = {}) {
  const initialProps: Props = {
    touches: 0,
    terminalOpen: false,
    open: true,
    ...over,
  };
  return renderHook(
    (p: Props) =>
      useDiffPanel({
        sessionId: "s1",
        sessionRepos: [],
        warm: true,
        touches: String(p.touches),
        viewShown: p.viewShown ?? true,
        turnOpen: p.turnOpen ?? true,
        terminalOpen: p.terminalOpen,
        open: p.open,
        show: () => {},
      }),
    { initialProps },
  );
}

describe("useDiffPanel reads again by itself", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.mocked(api.getSession).mockReset();
    vi.mocked(api.getSession).mockReturnValue(new Promise(() => {}));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("once per window for the calls that changed files, at its end", () => {
    const { rerender } = mount();
    const base = reads();
    rerender({ touches: 1, terminalOpen: false, open: true });
    rerender({ touches: 2, terminalOpen: false, open: true });
    act(() => vi.advanceTimersByTime(TOUCH_MS - 1));
    rerender({ touches: 3, terminalOpen: false, open: true });
    expect(reads()).toBe(base);
    act(() => vi.advanceTimersByTime(1));
    expect(reads()).toBe(base + 1);
    // The window is over: the next call opens a new one.
    rerender({ touches: 4, terminalOpen: false, open: true });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base + 2);
  });

  it("not while the panel is closed", () => {
    const { rerender } = mount({ open: false });
    const base = reads();
    rerender({ touches: 1, terminalOpen: false, open: false });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base);
    // A window opened, then the panel closed: dropped.
    rerender({ touches: 1, terminalOpen: false, open: true });
    rerender({ touches: 2, terminalOpen: false, open: true });
    rerender({ touches: 2, terminalOpen: false, open: false });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base);
    // Open, the same call reads: the closed case could have.
    rerender({ touches: 3, terminalOpen: false, open: true });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base + 1);
  });

  it("when the terminal closes, while shown", () => {
    const { rerender } = mount({ terminalOpen: true });
    const base = reads();
    rerender({ touches: 0, terminalOpen: false, open: true });
    expect(reads()).toBe(base + 1);
    rerender({ touches: 0, terminalOpen: true, open: false });
    rerender({ touches: 0, terminalOpen: false, open: false });
    expect(reads()).toBe(base + 1);
  });

  it("when the tab shows again, while shown", () => {
    const state = vi.spyOn(document, "visibilityState", "get");
    const { rerender } = mount();
    const base = reads();
    state.mockReturnValue("hidden");
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(reads()).toBe(base);
    state.mockReturnValue("visible");
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(reads()).toBe(base + 1);
    rerender({ touches: 0, terminalOpen: false, open: false });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(reads()).toBe(base + 1);
    state.mockRestore();
  });

  it("once when the turn ends inside a window: that read covers it", () => {
    const { rerender } = mount();
    const base = reads();
    rerender({ touches: 1, terminalOpen: false, open: true });
    rerender({ touches: 1, terminalOpen: false, open: true, turnOpen: false });
    expect(reads()).toBe(base + 1);
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base + 1);
  });

  it("not while the view is hidden, once when it shows again", () => {
    const { rerender } = mount({ viewShown: false });
    const base = reads();
    rerender({ touches: 1, terminalOpen: false, open: true, viewShown: false });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base);
    rerender({ touches: 1, terminalOpen: false, open: true, viewShown: true });
    expect(reads()).toBe(base + 1);
  });
});
