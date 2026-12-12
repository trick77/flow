import { act, renderHook } from "@testing-library/react";

import {
  NOTICE_MS,
  notify,
  resetNotices,
  show,
  useNotices,
  type Notice,
} from "./store";

const pinned: Notice = { title: "Pinned", body: "Tidy", icon: "pin" };
const failed: Notice = {
  title: "That did not work",
  body: "The sandbox is not running.",
  icon: "alert",
  error: true,
};

const titles = (r: { current: ReturnType<typeof useNotices> }) =>
  r.current.map((v) => v.notice.title);

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
});

describe("notice store", () => {
  it("ends a notice after NOTICE_MS, an error never", () => {
    const { result } = renderHook(() => useNotices());
    act(() => {
      show("a", pinned);
      show("b", failed);
    });
    act(() => vi.advanceTimersByTime(NOTICE_MS * 10));
    expect(titles(result)).toEqual(["That did not work"]);
  });

  it("restarts the timer on a new showing", () => {
    const { result } = renderHook(() => useNotices());
    act(() => show("a", { ...pinned, seq: 1 }));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 100));
    act(() => show("a", { ...pinned, seq: 2 }));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(result.current).toHaveLength(1);
    act(() => vi.advanceTimersByTime(1));
    expect(result.current).toHaveLength(0);
  });

  it("calls onDismiss instead of clearing when one is given", () => {
    const { result } = renderHook(() => useNotices());
    const onDismiss = vi.fn();
    act(() => show("a", pinned, { ms: null, onDismiss }));
    act(() => result.current[0].dismiss());
    expect(onDismiss).toHaveBeenCalledTimes(1);
    expect(result.current).toHaveLength(1);
  });

  it("re-announces the same sentence from notify in one slot", () => {
    const { result } = renderHook(() => useNotices());
    let a = "";
    let b = "";
    act(() => {
      a = notify(pinned);
      b = notify(pinned);
      notify({ ...pinned, body: "Other" });
    });
    expect(b).toBe(a);
    expect(result.current).toHaveLength(2);
  });
});
