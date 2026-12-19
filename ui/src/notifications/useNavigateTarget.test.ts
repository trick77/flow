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
  it("reads a session or a page from the path or an older query", () => {
    expect(parseTarget("/session/s1")).toEqual({ view: "session", id: "s1" });
    expect(parseTarget("/new?x=1#y")).toEqual({ view: "new" });
    expect(parseTarget("/?session=s1")).toEqual({ view: "session", id: "s1" });
    expect(parseTarget("?view=settings")).toEqual({ view: "settings" });
  });

  it("reads nothing else, never another origin", () => {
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
    expect(
      navigateMessage({ type: "flow:navigate", url: "/session/a" }),
    ).toEqual({ view: "session", id: "a" });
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
  { answer }: { answer?: () => Promise<void> } = {},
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
    { initialProps: props },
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
    const { onSession, reload } = mount();
    expect(onSession).not.toHaveBeenCalled();
    expect(reload).not.toHaveBeenCalled();
  });

  it("follows Back and Forward", () => {
    const { onSession, onView, onNone } = mount();
    pop("/session/s2");
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
    pop("/projects");
    expect(onView).toHaveBeenCalledExactlyOnceWith("projects");
    pop("/");
    expect(onNone).toHaveBeenCalledTimes(1);
  });

  it("carries a settings target's tab through", () => {
    const { onView } = mount();
    pop("/settings/sandbox");
    expect(onView).toHaveBeenCalledExactlyOnceWith(
      "settings",
      undefined,
      "sandbox",
    );
  });

  it("opens a signal's own page with its id, from the address and from a worker", () => {
    push = installPush();
    const { onView } = mount();
    pop("/signals/sig1");
    expect(onView).toHaveBeenCalledExactlyOnceWith("signals", "sig1");
    act(() => workerMessage({ type: "flow:navigate", url: "/signals/sig2" }));
    expect(onView).toHaveBeenLastCalledWith("signals", "sig2");
    pop("/signals");
    expect(onView).toHaveBeenLastCalledWith("signals");
    expect(onView).toHaveBeenCalledTimes(3);
  });

  it("waits for the lists before applying a target", () => {
    const { onSession, result, rerender } = mount({ loaded: false, reads: 0 });
    pop("/session/s2");
    expect(result.current.pending).toBe(true);
    expect(onSession).not.toHaveBeenCalled();
    rerender({ loaded: true, sessionIds: ["s1", "s2"], reads: 1 });
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
  });

  describe("a session from Back and Forward the list does not hold", () => {
    it("reads the lists once and opens it when they bring it", () => {
      const { onSession, reload, rerender } = mount();
      pop("/session/s9");
      expect(reload).toHaveBeenCalledTimes(1);
      rerender({ loaded: true, sessionIds: ["s1", "s9"], reads: 2 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
    });

    it("gives up after a read applied without it", async () => {
      const { onSession, reload, rerender, result } = mount(
        {},
        { answer: () => Promise.reject(new Error("offline")) },
      );
      pop("/session/s9");
      await act(async () => {});
      expect(result.current.pending).toBe(true);
      rerender({ loaded: true, sessionIds: ["s1", "s2", "s3"], reads: 2 });
      expect(result.current.pending).toBe(false);
      rerender({ loaded: true, sessionIds: ["s9"], reads: 3 });
      expect(onSession).not.toHaveBeenCalled();
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("drops a waiting target on cancel and on an address naming nothing", () => {
      const { onSession, rerender, result } = mount();
      pop("/session/s9");
      act(() => result.current.cancel());
      expect(result.current.pending).toBe(false);
      pop("/session/s8");
      pop("/");
      rerender({ loaded: true, sessionIds: ["s8", "s9"], reads: 1 });
      expect(onSession).not.toHaveBeenCalled();
    });
  });

  describe("a worker's session the list does not hold yet", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());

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
      const { onSession, onView, rerender } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s8" }));
      act(() => workerMessage({ type: "flow:navigate", url: "/?session=s9" }));
      rerender({ loaded: true, sessionIds: ["s8"], reads: 1 });
      expect(onSession).not.toHaveBeenCalled();
      rerender({ loaded: true, sessionIds: ["s8", "s9"], reads: 1 });
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s9");
      // A page replaces a session waiting.
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s7" }));
      act(() => workerMessage({ type: "flow:navigate", url: "/settings" }));
      expect(onView).toHaveBeenCalledExactlyOnceWith(
        "settings",
        undefined,
        "general",
      );
      rerender({ loaded: true, sessionIds: ["s7"], reads: 1 });
      expect(onSession).toHaveBeenCalledTimes(1);
    });

    it("gives way to Back and Forward", () => {
      push = installPush();
      const { onSession, rerender } = mount();
      act(() => workerMessage({ type: "flow:navigate", url: "/session/s8" }));
      pop("/session/s2");
      expect(onSession).toHaveBeenCalledExactlyOnceWith("s2");
      rerender({ loaded: true, sessionIds: ["s2", "s8"], reads: 1 });
      expect(onSession).toHaveBeenCalledTimes(1);
    });
  });

  it("follows the service worker's messages, ignoring foreign shapes", () => {
    push = installPush();
    const { onSession } = mount();
    act(() => workerMessage({ type: "flow:navigate", url: "/session/s1" }));
    expect(onSession).toHaveBeenCalledExactlyOnceWith("s1");
    act(() => {
      workerMessage({ type: "flow:navigate", url: "https://x/session/s2" });
      workerMessage({ type: "something", url: "/session/s2" });
      workerMessage("hello");
    });
    expect(onSession).toHaveBeenCalledTimes(1);
  });
});
