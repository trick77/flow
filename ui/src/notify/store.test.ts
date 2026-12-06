import { act, renderHook } from "@testing-library/react";

import {
  clear,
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
    expect(titles(result)).toEqual(["Pinned", "That did not work"]);
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(titles(result)).toEqual(["That did not work"]);
    act(() => vi.advanceTimersByTime(NOTICE_MS * 10));
    expect(titles(result)).toEqual(["That did not work"]);
  });

  it("keeps the timer across an update in place, restarts it on a new showing", () => {
    const { result } = renderHook(() => useNotices());
    act(() => show("a", { ...pinned, seq: 1 }));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 100));
    act(() => show("a", { ...pinned, title: "Still pinned", seq: 1 }));
    act(() => vi.advanceTimersByTime(100));
    expect(result.current).toHaveLength(0);

    act(() => show("a", { ...pinned, seq: 1 }));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 100));
    act(() => show("a", { ...pinned, seq: 2 }));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(result.current).toHaveLength(1);
    act(() => vi.advanceTimersByTime(1));
    expect(result.current).toHaveLength(0);
  });

  it("moves a slot to the end on a new showing, keeps its place otherwise", () => {
    const { result } = renderHook(() => useNotices());
    act(() => {
      show("a", { ...pinned, seq: 1 });
      show("b", failed);
    });
    act(() => show("a", { ...pinned, title: "Still pinned", seq: 1 }));
    expect(titles(result)).toEqual(["Still pinned", "That did not work"]);
    act(() => show("a", { ...pinned, seq: 2 }));
    expect(titles(result)).toEqual(["That did not work", "Pinned"]);
  });

  it("calls onDismiss instead of clearing when one is given", () => {
    const { result } = renderHook(() => useNotices());
    const onDismiss = vi.fn();
    act(() => show("a", pinned, { ms: null, onDismiss }));
    act(() => result.current[0].dismiss());
    expect(onDismiss).toHaveBeenCalledTimes(1);
    expect(result.current).toHaveLength(1);
    act(() => clear("a"));
    expect(result.current).toHaveLength(0);
  });

  it("re-announces the same sentence from notify, with a new seq and a fresh timer", () => {
    const { result } = renderHook(() => useNotices());
    let a = "";
    let b = "";
    act(() => {
      a = notify(pinned);
    });
    act(() => vi.advanceTimersByTime(NOTICE_MS - 100));
    act(() => {
      b = notify(pinned);
    });
    expect(b).toBe(a);
    expect(result.current).toHaveLength(1);
    expect(result.current[0].notice.seq).toBe(1);
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(result.current).toHaveLength(1);
    act(() => vi.advanceTimersByTime(1));
    expect(result.current).toHaveLength(0);

    // Another sentence gets its own slot.
    act(() => {
      notify(pinned);
      notify({ ...pinned, body: "Other" });
    });
    expect(result.current).toHaveLength(2);
  });

  it("leaves a show slot alone when notify has the same sentence", () => {
    const { result } = renderHook(() => useNotices());
    act(() => {
      show("rows", pinned, { ms: null });
      notify(pinned);
    });
    expect(result.current.map((v) => v.id)).toHaveLength(2);
  });

  it("keeps the snapshot stable while nothing changes", () => {
    const { result, rerender } = renderHook(() => useNotices());
    act(() => show("a", pinned));
    const before = result.current;
    rerender();
    expect(result.current).toBe(before);
    act(() => clear("missing"));
    expect(result.current).toBe(before);
  });
});
