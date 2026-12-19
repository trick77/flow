import { act, renderHook } from "@testing-library/react";

import { usePoll } from "./usePoll";

// hidden sets the tab's visibility and tells the document.
function hidden(on: boolean) {
  Object.defineProperty(document, "hidden", {
    value: on,
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

describe("usePoll", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    Reflect.deleteProperty(document, "hidden");
  });

  it("reads at once, every tick while visible, at once when shown, one read at a time", async () => {
    let answer: () => void = () => undefined;
    const read = vi.fn(
      () => new Promise<void>((resolve) => (answer = resolve)),
    );
    const { unmount } = renderHook(() => usePoll(read, 1000));
    expect(read).toHaveBeenCalledTimes(1);
    // Still out: the tick asks nothing.
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(read).toHaveBeenCalledTimes(1);
    await act(async () => answer());
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(read).toHaveBeenCalledTimes(2);
    await act(async () => answer());
    // Hidden: no reads; shown again: one at once.
    act(() => hidden(true));
    await act(() => vi.advanceTimersByTimeAsync(5000));
    expect(read).toHaveBeenCalledTimes(2);
    act(() => hidden(false));
    expect(read).toHaveBeenCalledTimes(3);
    await act(async () => answer());
    unmount();
    await act(() => vi.advanceTimersByTimeAsync(5000));
    act(() => hidden(false));
    expect(read).toHaveBeenCalledTimes(3);
  });

  it("says an answer is stale once the component went", async () => {
    let current: () => boolean = () => true;
    const read = vi.fn((c: () => boolean) => {
      current = c;
      return Promise.resolve();
    });
    const { unmount } = renderHook(() => usePoll(read, null));
    expect(current()).toBe(true);
    unmount();
    expect(current()).toBe(false);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("waits for the first tick when not immediate, reads nothing when read is null", async () => {
    const read = vi.fn(() => Promise.resolve());
    const { rerender } = renderHook(
      ({ on }: { on: boolean }) => usePoll(on ? read : null, 1000, false),
      { initialProps: { on: false } },
    );
    await act(() => vi.advanceTimersByTimeAsync(3000));
    expect(read).not.toHaveBeenCalled();
    rerender({ on: true });
    expect(read).not.toHaveBeenCalled();
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(read).toHaveBeenCalledTimes(1);
  });
});
