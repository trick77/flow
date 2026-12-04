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

function mount(loaded: boolean, sessionIds: string[] = ["s1", "s2"]) {
  const onSession = vi.fn();
  const onView = vi.fn();
  const hook = renderHook(
    (p: { loaded: boolean; sessionIds: string[] }) =>
      useNavigateTarget({ ...p, onSession, onView }),
    { initialProps: { loaded, sessionIds } },
  );
  return { ...hook, onSession, onView };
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

  it("ignores a session the list does not hold, and leaves other queries", () => {
    window.history.replaceState(null, "", "/?session=gone");
    const { onSession } = mount(true);
    expect(onSession).not.toHaveBeenCalled();
    expect(window.location.search).toBe("");
    window.history.replaceState(null, "", "/?other=1");
    mount(true);
    expect(window.location.search).toBe("?other=1");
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

  it("stops listening when unmounted", () => {
    push = installPush();
    const { unmount, onSession } = mount(true);
    unmount();
    workerMessage({ type: "flow:navigate", url: "/?session=s1" });
    expect(onSession).not.toHaveBeenCalled();
  });
});
