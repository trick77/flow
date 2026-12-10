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
});

describe("parseTarget", () => {
  it("reads a session or a page from the path", () => {
    expect(parseTarget("/session/s1")).toEqual({ view: "session", id: "s1" });
    expect(parseTarget("/settings")).toEqual({ view: "settings" });
    expect(parseTarget("/logs")).toEqual({ view: "logs" });
    expect(parseTarget("/new?x=1#y")).toEqual({ view: "new" });
  });

  it("reads the query older links carry", () => {
    expect(parseTarget("/?session=s1")).toEqual({ view: "session", id: "s1" });
    expect(parseTarget("?view=settings")).toEqual({ view: "settings" });
    expect(parseTarget("/?view=projects")).toEqual({ view: "projects" });
  });

  it("reads nothing else", () => {
    expect(parseTarget("")).toBeNull();
    expect(parseTarget("/")).toBeNull();
    expect(parseTarget("/?session=")).toBeNull();
    expect(parseTarget("/?view=logs")).toBeNull();
    expect(parseTarget("//evil.example/session/s1")).toBeNull();
    expect(parseTarget("/\\evil.example/session/s1")).toBeNull();
    expect(parseTarget("//evil.example/?session=s1")).toBeNull();
    expect(parseTarget("/\\evil.example/?session=s1")).toBeNull();
    expect(parseTarget("https://evil.example/settings")).toBeNull();
    expect(parseTarget("https://evil.example/?view=settings")).toBeNull();
    expect(parseTarget("http://[::")).toBeNull();
  });
});

describe("navigateMessage", () => {
  it("takes only flow:navigate with a path", () => {
    const a = { view: "session", id: "a" };
    expect(
      navigateMessage({ type: "flow:navigate", url: "/session/a" }),
    ).toEqual(a);
    expect(
      navigateMessage({ type: "flow:navigate", url: "/?session=a" }),
    ).toEqual(a);
    expect(navigateMessage(null)).toBeNull();
    expect(navigateMessage("flow:navigate")).toBeNull();
    expect(navigateMessage({ type: "other", url: "/session/a" })).toBeNull();
    expect(navigateMessage({ type: "flow:navigate", url: 1 })).toBeNull();
    expect(
      navigateMessage({ type: "flow:navigate", url: "?session=a" }),
    ).toBeNull();
  });
});

interface Props {
  loaded: boolean;
  sessionIds: string[];
  reads: number;
}

// mount renders the hook; reload answers with answer (a promise that never
// settles by default).
function mount(
  initial: Partial<Props> = {},
  {
    reactStrictMode = false,
    answer,
  }: { reactStrictMode?: boolean; answer?: () => Promise<void> } = {},
) {
  const onSession = vi.fn();
  const onView = vi.fn();
  const onNone = vi.fn();
  const reload = vi.fn(answer ?? (() => new Promise<void>(() => {})));
  const props: Props = {
    loaded: true,
    sessionIds: ["s1", "s2"],
    reads: 1,
    ...initial,
  };
  const hook = renderHook(
    (p: Props) =>
      useNavigateTarget({ ...p, onSession, onView, onNone, reload }),
    { initialProps: props, reactStrictMode },
  );
  return { ...hook, onSession, onView, onNone, reload };
}

// pop moves the address as Back or Forward would.
function pop(address: string) {
  act(() => {
    window.history.pushState(null, "", address);
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
}

describe("useNavigateTarget", () => {
  it("takes nothing from the address at mount: that is the app's state", () => {
    window.history.replaceState(null, "", "/session/s2");
    const { onSession, reload, result, rerender } = mount({ loaded: false });
    expect(result.current.pending).toBe(false);
    rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 1 });
    expect(onSession).not.toHaveBeenCalled();
    expect(reload).not.toHaveBeenCalled();
    expect(result.current.pending).toBe(false);
  });

  it("follows Back and Forward", () => {
    const { onSession, onView, onNone, result } = mount();
    pop("/session/s2");
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
    pop("/projects");
    expect(onView).toHaveBeenCalledExactlyOnceWith("projects");
    pop("/?view=settings");
    expect(onView).toHaveBeenLastCalledWith("settings");
    expect(onNone).not.toHaveBeenCalled();
    expect(result.current.pending).toBe(false);
  });

  it("names the schedule of a schedule's own page, none for the list", () => {
    const { onView } = mount();
    pop("/schedules");
    expect(onView).toHaveBeenLastCalledWith("schedules");
    pop("/schedules/sc1");
    expect(onView).toHaveBeenLastCalledWith("schedules", "sc1");
    expect(onView).toHaveBeenCalledTimes(2);
  });

  it("says when Back leads to an address naming nothing", () => {
    const { onSession, onNone, result, rerender } = mount();
    pop("/session/s9");
    expect(result.current.pending).toBe(true);
    pop("/");
    expect(onNone).toHaveBeenCalledTimes(1);
    expect(result.current.pending).toBe(false);
    pop("/elsewhere");
    expect(onNone).toHaveBeenCalledTimes(2);
    // The target waiting before is gone.
    rerender({ loaded: true, sessionIds: ["s9"], reads: 2 });
    expect(onSession).not.toHaveBeenCalled();
  });

  it("waits for the lists before applying a target", () => {
    const { onSession, result, rerender } = mount({
      loaded: false,
      reads: 0,
    });
    pop("/session/s2");
    expect(result.current.pending).toBe(true);
    expect(onSession).not.toHaveBeenCalled();
    rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 1 });
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
    expect(result.current.pending).toBe(false);
  });

  it("stops following Back and Forward when unmounted", () => {
    const { unmount, onSession, onNone } = mount();
    unmount();
    window.history.pushState(null, "", "/session/s2");
    window.dispatchEvent(new PopStateEvent("popstate"));
    window.history.pushState(null, "", "/");
    window.dispatchEvent(new PopStateEvent("popstate"));
    expect(onSession).not.toHaveBeenCalled();
    expect(onNone).not.toHaveBeenCalled();
  });

  describe("a session from Back and Forward the list does not hold", () => {
    it("reads the lists once and opens it when they bring it", () => {
      const { onSession, reload, rerender, result } = mount();
      pop("/session/s9");
      expect(reload).toHaveBeenCalledTimes(1);
      expect(result.current.pending).toBe(true);
      rerender({ loaded: true, sessionIds: ["s1", "s9"], reads: 2 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      expect(result.current.pending).toBe(false);
    });

    it("outlives a failed and a dropped read, gives up after one applied", async () => {
      vi.useFakeTimers();
      onTestFinished(() => {
        vi.useRealTimers();
      });
      const { onSession, reload, rerender, result } = mount(
        {},
        {
          answer: () => Promise.reject(new Error("offline")),
        },
      );
      pop("/session/s9");
      // Rejected: nothing was applied, it keeps waiting, no clock.
      await act(async () => {});
      expect(result.current.pending).toBe(true);
      expect(vi.getTimerCount()).toBe(0);
      // A list change from the stream, no read applied: still waiting, and
      // the lists are not asked for again.
      rerender({ loaded: true, sessionIds: ["s1"], reads: 1 });
      rerender({ loaded: true, sessionIds: ["s1", "s2", "s3"], reads: 1 });
      expect(result.current.pending).toBe(true);
      expect(reload).toHaveBeenCalledTimes(1);
      // A read applied without it: gone.
      rerender({ loaded: true, sessionIds: ["s1", "s2", "s3"], reads: 2 });
      expect(result.current.pending).toBe(false);
      rerender({ loaded: true, sessionIds: ["s9"], reads: 3 });
      expect(onSession).not.toHaveBeenCalled();
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("drops a waiting target on cancel", () => {
      const { onSession, rerender, result } = mount();
      pop("/session/s9");
      expect(result.current.pending).toBe(true);
      act(() => result.current.cancel());
      expect(result.current.pending).toBe(false);
      rerender({ loaded: true, sessionIds: ["s9"], reads: 1 });
      expect(onSession).not.toHaveBeenCalled();
    });
  });

  describe("a worker's session the list does not hold yet", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());

    it("waits 10 s, applied reads or not", () => {
      push = installPush();
      const { onSession, reload, rerender, result } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s9" }));
      expect(reload).toHaveBeenCalledTimes(1);
      rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 2 });
      expect(result.current.pending).toBe(true);
      act(() => vi.advanceTimersByTime(9_000));
      rerender({ loaded: true, sessionIds: ["s1", "s9"], reads: 3 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      expect(result.current.pending).toBe(false);
      expect(vi.getTimerCount()).toBe(0);
    });

    it("gives up after 10 s", () => {
      push = installPush();
      const { onSession, rerender, result } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s9" }));
      act(() => vi.advanceTimersByTime(10_000));
      expect(result.current.pending).toBe(false);
      rerender({ loaded: true, sessionIds: ["s9"], reads: 1 });
      expect(onSession).not.toHaveBeenCalled();
    });

    it("gives way to a newer target", () => {
      push = installPush();
      const { onSession, onView, reload, rerender } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s8" }));
      act(() => workerMessage({ type: "flow:navigate", url: "/?session=s9" }));
      // Each new target may read the lists once.
      expect(reload).toHaveBeenCalledTimes(2);
      rerender({ loaded: true, sessionIds: ["s8"], reads: 1 });
      expect(onSession).not.toHaveBeenCalled();
      rerender({ loaded: true, sessionIds: ["s8", "s9"], reads: 1 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      // A page replaces a session waiting, and its clock goes with it.
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s7" }));
      act(() => workerMessage({ type: "flow:navigate", url: "/settings" }));
      expect(onView).toHaveBeenCalledExactlyOnceWith("settings");
      rerender({ loaded: true, sessionIds: ["s7"], reads: 1 });
      expect(onSession).toHaveBeenCalledTimes(1);
      expect(vi.getTimerCount()).toBe(0);
    });

    it("gives way to Back and Forward, its clock with it", () => {
      push = installPush();
      const { onSession, rerender } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s8" }));
      expect(vi.getTimerCount()).toBe(1);
      pop("/session/s2");
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
      expect(vi.getTimerCount()).toBe(0);
      rerender({ loaded: true, sessionIds: ["s2", "s8"], reads: 1 });
      expect(onSession).toHaveBeenCalledTimes(1);
    });

    it("drops its clock on cancel and when unmounted", () => {
      push = installPush();
      const first = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s9" }));
      expect(vi.getTimerCount()).toBe(1);
      act(() => first.result.current.cancel());
      expect(vi.getTimerCount()).toBe(0);
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s9" }));
      expect(vi.getTimerCount()).toBe(1);
      first.unmount();
      expect(vi.getTimerCount()).toBe(0);
    });

    it("keeps its target through Strict Mode's second mount", () => {
      push = installPush();
      const { onSession, rerender } = mount(
        { loaded: false, reads: 0 },
        { reactStrictMode: true },
      );
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s2" }));
      rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 1 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
    });
  });

  it("follows the service worker's messages, ignoring foreign shapes", () => {
    push = installPush();
    const { onSession, onView, rerender } = mount({ loaded: false, reads: 0 });
    act(() => workerMessage({ type: "flow:navigate", url: "/session/s1" }));
    expect(onSession).not.toHaveBeenCalled();
    rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 1 });
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s1");
    act(() => workerMessage({ type: "flow:navigate", url: "/?view=projects" }));
    expect(onView).toHaveBeenCalledExactlyOnceWith("projects");
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s2" }));
    expect(onSession).toHaveBeenLastCalledWith("s2");
    act(() => {
      workerMessage({ type: "flow:navigate", url: "https://x/session/s1" });
      workerMessage({ type: "something", url: "/session/s1" });
      workerMessage({ type: "flow:navigate", url: "/session/nope" });
      workerMessage("hello");
    });
    expect(onSession).toHaveBeenCalledTimes(2);
    expect(onView).toHaveBeenCalledTimes(1);
  });

  it("tells the worker it took a well-formed target, waiting or not", () => {
    push = installPush();
    mount();
    const taken = { type: "flow:navigated" };
    let answers: unknown[] = [];
    for (const url of ["/session/s1", "/?session=unknown", "/projects"]) {
      act(() => {
        answers = workerMessage({ type: "flow:navigate", url }, true);
      });
      expect(answers).toEqual([taken]);
    }
    for (const data of [
      { type: "flow:navigate", url: "/?view=logs" },
      { type: "flow:navigate", url: "https://x/session/s1" },
      { type: "other", url: "/session/s1" },
    ]) {
      act(() => {
        answers = workerMessage(data, true);
      });
      expect(answers).toEqual([]);
    }
  });

  it("stops listening when unmounted", () => {
    push = installPush();
    const { unmount, onSession } = mount();
    unmount();
    workerMessage({ type: "flow:navigate", url: "/session/s1" });
    expect(onSession).not.toHaveBeenCalled();
  });
});
