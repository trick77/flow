import { act, renderHook } from "@testing-library/react";

import { tabId, usePresence } from "./usePresence";

interface Post {
  body: { tab: string; active: boolean };
  keepalive: boolean;
}

let focused = true;
let posts: Post[] = [];

beforeEach(() => {
  focused = true;
  posts = [];
  vi.useFakeTimers();
  vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      posts.push({
        body: JSON.parse(String(init.body)),
        keepalive: init.keepalive === true,
      });
      return new Response(null, { status: 204 });
    }),
  );
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function blur() {
  focused = false;
  act(() => {
    window.dispatchEvent(new Event("blur"));
  });
}

function focus() {
  focused = true;
  act(() => {
    window.dispatchEvent(new Event("focus"));
  });
}

describe("tabId", () => {
  it("is 16 characters the server takes, new each time", () => {
    const a = tabId();
    expect(a).toMatch(/^[A-Za-z0-9_-]{16}$/);
    expect(tabId()).not.toBe(a);
  });
});

describe("usePresence", () => {
  it("posts at once, then every 20 s while in front", async () => {
    renderHook(() => usePresence());
    expect(posts).toHaveLength(1);
    expect(posts[0].body.active).toBe(true);
    expect(posts[0].keepalive).toBe(false);
    expect(posts[0].body.tab).toMatch(/^[A-Za-z0-9_-]{16}$/);
    await act(() => vi.advanceTimersByTimeAsync(19_999));
    expect(posts).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(posts).toHaveLength(2);
    expect(posts[1].body).toEqual(posts[0].body);
  });

  it("posts inactive once on blur, with keepalive, then stays silent", async () => {
    renderHook(() => usePresence());
    const tab = posts[0].body.tab;
    blur();
    blur();
    expect(posts).toHaveLength(2);
    expect(posts[1]).toEqual({ body: { tab, active: false }, keepalive: true });
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(posts).toHaveLength(2);
    focus();
    expect(posts[2].body).toEqual({ tab, active: true });
  });

  it("says inactive when the tab hides or the page goes away", () => {
    const { unmount } = renderHook(() => usePresence());
    const hidden = vi
      .spyOn(document, "visibilityState", "get")
      .mockReturnValue("hidden");
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(posts.map((p) => p.body.active)).toEqual([true, false]);
    hidden.mockReturnValue("visible");
    act(() => {
      window.dispatchEvent(new Event("pageshow"));
    });
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(posts.map((p) => p.body.active)).toEqual([true, false, true, false]);
    unmount();
    expect(posts).toHaveLength(4);
  });

  it("sends nothing while the page is not in front", async () => {
    focused = false;
    renderHook(() => usePresence());
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(posts).toEqual([]);
  });

  it("ignores failures and stops on unmount", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        posts.push({ body: { tab: "", active: true }, keepalive: false });
        throw new Error("offline");
      }),
    );
    const { unmount } = renderHook(() => usePresence());
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    unmount();
    expect(posts).toHaveLength(3);
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(posts).toHaveLength(3);
  });
});
