import { act, renderHook } from "@testing-library/react";

import { installPush, workerMessage, type FakePush } from "../test/fakePush";
import {
  navigateMessage,
  parseTarget,
  useNavigateTarget,
} from "./useNavigateTarget";

let push: FakePush | undefined;

afterEach(() => {
  push?.uninstall();
  push = undefined;
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

describe("parseTarget", () => {
  it("reads a session or a page from the query", () => {
    expect(parseTarget("/?session=s1")).toEqual({ session: "s1" });
    expect(parseTarget("?view=settings")).toEqual({ view: "settings" });
    expect(parseTarget("/?view=projects")).toEqual({ view: "projects" });
  });

  it("reads nothing else", () => {
    expect(parseTarget("")).toBeNull();
    expect(parseTarget("/?session=")).toBeNull();
    expect(parseTarget("/?view=logs")).toBeNull();
    expect(parseTarget("//evil.example/?session=s1")).toBeNull();
    expect(parseTarget("/\\evil.example/?session=s1")).toBeNull();
    expect(parseTarget("https://evil.example/?view=settings")).toBeNull();
    expect(parseTarget("http://[::")).toBeNull();
  });
});

describe("navigateMessage", () => {
  it("takes only flow:navigate with a path", () => {
    expect(
      navigateMessage({ type: "flow:navigate", url: "/?session=a" }),
    ).toEqual({ session: "a" });
    expect(navigateMessage(null)).toBeNull();
    expect(navigateMessage("flow:navigate")).toBeNull();
    expect(navigateMessage({ type: "other", url: "/?session=a" })).toBeNull();
    expect(navigateMessage({ type: "flow:navigate", url: 1 })).toBeNull();
    expect(
      navigateMessage({ type: "flow:navigate", url: "?session=a" }),
    ).toBeNull();
  });
});

function mount(
  loaded: boolean,
  sessionIds: string[] = ["s1", "s2"],
  reactStrictMode = false,
) {
  const onSession = vi.fn();
  const onView = vi.fn();
  const reload = vi.fn();
  const hook = renderHook(
    (p: { loaded: boolean; sessionIds: string[] }) =>
      useNavigateTarget({ ...p, onSession, onView, reload }),
    { initialProps: { loaded, sessionIds }, reactStrictMode },
  );
  return { ...hook, onSession, onView, reload };
}

describe("useNavigateTarget", () => {
  it("applies the address's session once the sessions are loaded, once", () => {
    window.history.replaceState(null, "", "/?session=s2&keep=1#x");
    const { rerender, onSession } = mount(false);
    // The address loses it at once; the rest stays.
    expect(window.location.search).toBe("?keep=1");
    expect(window.location.hash).toBe("#x");
    expect(onSession).not.toHaveBeenCalled();
    rerender({ loaded: true, sessionIds: ["s1", "s2"] });
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
    rerender({ loaded: true, sessionIds: ["s1", "s2", "s3"] });
    expect(onSession).toHaveBeenCalledTimes(1);
  });

  it("applies a page and strips the query", () => {
    window.history.replaceState(null, "", "/?view=settings");
    const { onView } = mount(true);
    expect(onView).toHaveBeenCalledExactlyOnceWith("settings");
    expect(window.location.search).toBe("");
  });

  it("keeps the address's target through Strict Mode's second mount", () => {
    window.history.replaceState(null, "", "/?view=settings");
    const { onView, rerender } = mount(false, [], true);
    rerender({ loaded: true, sessionIds: [] });
    expect(onView).toHaveBeenCalledExactlyOnceWith("settings");
  });

  it("leaves a query without a target alone", () => {
    window.history.replaceState(null, "", "/?other=1");
    const { reload } = mount(true);
    expect(window.location.search).toBe("?other=1");
    expect(reload).not.toHaveBeenCalled();
  });

  describe("a session the list does not hold yet", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());

    it("reads the lists once and opens it when they bring it", () => {
      window.history.replaceState(null, "", "/?session=s9");
      const { onSession, reload, rerender } = mount(true);
      expect(window.location.search).toBe("");
      expect(onSession).not.toHaveBeenCalled();
      expect(reload).toHaveBeenCalledTimes(1);
      rerender({ loaded: true, sessionIds: ["s1", "s2", "s3"] });
      expect(reload).toHaveBeenCalledTimes(1);
      act(() => vi.advanceTimersByTime(9_000));
      rerender({ loaded: true, sessionIds: ["s1", "s9"] });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      rerender({ loaded: true, sessionIds: ["s9"] });
      expect(onSession).toHaveBeenCalledTimes(1);
    });

    it("gives up after 10 s", () => {
      window.history.replaceState(null, "", "/?session=s9");
      const { onSession, rerender } = mount(true);
      act(() => vi.advanceTimersByTime(10_000));
      rerender({ loaded: true, sessionIds: ["s9"] });
      expect(onSession).not.toHaveBeenCalled();
    });

    it("gives way to a newer target", () => {
      push = installPush();
      const { onSession, onView, reload, rerender } = mount(true);
      act(() => workerMessage({ type: "flow:navigate", url: "/?session=s8" }));
      act(() => workerMessage({ type: "flow:navigate", url: "/?session=s9" }));
      // Each new target may read the lists once.
      expect(reload).toHaveBeenCalledTimes(2);
      rerender({ loaded: true, sessionIds: ["s8"] });
      expect(onSession).not.toHaveBeenCalled();
      rerender({ loaded: true, sessionIds: ["s8", "s9"] });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      // A page replaces a session waiting, and its clock goes with it.
      act(() => workerMessage({ type: "flow:navigate", url: "/?session=s7" }));
      act(() =>
        workerMessage({ type: "flow:navigate", url: "/?view=settings" }),
      );
      expect(onView).toHaveBeenCalledExactlyOnceWith("settings");
      rerender({ loaded: true, sessionIds: ["s7"] });
      expect(onSession).toHaveBeenCalledTimes(1);
      expect(vi.getTimerCount()).toBe(0);
    });

    it("drops its clock when unmounted", () => {
      window.history.replaceState(null, "", "/?session=s9");
      const { unmount } = mount(true);
      expect(vi.getTimerCount()).toBe(1);
      unmount();
      expect(vi.getTimerCount()).toBe(0);
    });
  });

  it("follows the service worker's messages, ignoring foreign shapes", () => {
    push = installPush();
    const { onSession, onView, rerender } = mount(false);
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s1" }));
    expect(onSession).not.toHaveBeenCalled();
    rerender({ loaded: true, sessionIds: ["s1", "s2"] });
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s1");
    act(() => workerMessage({ type: "flow:navigate", url: "/?view=projects" }));
    expect(onView).toHaveBeenCalledExactlyOnceWith("projects");
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s2" }));
    expect(onSession).toHaveBeenLastCalledWith("s2");
    act(() => {
      workerMessage({ type: "flow:navigate", url: "https://x/?session=s1" });
      workerMessage({ type: "something", url: "/?session=s1" });
      workerMessage({ type: "flow:navigate", url: "/?session=nope" });
      workerMessage("hello");
    });
    expect(onSession).toHaveBeenCalledTimes(2);
    expect(onView).toHaveBeenCalledTimes(1);
  });

  it("tells the worker it took a well-formed target, waiting or not", () => {
    push = installPush();
    mount(true);
    const taken = { type: "flow:navigated" };
    let answers: unknown[] = [];
    act(() => {
      answers = workerMessage(
        { type: "flow:navigate", url: "/?session=s1" },
        true,
      );
    });
    expect(answers).toEqual([taken]);
    act(() => {
      answers = workerMessage(
        { type: "flow:navigate", url: "/?session=unknown" },
        true,
      );
    });
    expect(answers).toEqual([taken]);
    act(() => {
      answers = workerMessage(
        { type: "flow:navigate", url: "/?view=projects" },
        true,
      );
    });
    expect(answers).toEqual([taken]);
    for (const data of [
      { type: "flow:navigate", url: "/?view=logs" },
      { type: "flow:navigate", url: "https://x/?session=s1" },
      { type: "other", url: "/?session=s1" },
    ]) {
      act(() => {
        answers = workerMessage(data, true);
      });
      expect(answers).toEqual([]);
    }
  });

  it("stops listening when unmounted", () => {
    push = installPush();
    const { unmount, onSession } = mount(true);
    unmount();
    workerMessage({ type: "flow:navigate", url: "/?session=s1" });
    expect(onSession).not.toHaveBeenCalled();
  });
});
