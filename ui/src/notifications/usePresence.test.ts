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

// settled lets the posts under way finish: the next one goes only then.
async function settled() {
  await act(() => vi.advanceTimersByTimeAsync(0));
}

async function blur() {
  focused = false;
  act(() => {
    window.dispatchEvent(new Event("blur"));
  });
  await settled();
}

async function focus() {
  focused = true;
  act(() => {
    window.dispatchEvent(new Event("focus"));
  });
  await settled();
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
    await blur();
    await blur();
    expect(posts).toHaveLength(2);
    expect(posts[1]).toEqual({ body: { tab, active: false }, keepalive: true });
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(posts).toHaveLength(2);
    await focus();
    expect(posts[2].body).toEqual({ tab, active: true });
  });

  it("says inactive when the tab hides or the page goes away", async () => {
    const { unmount } = renderHook(() => usePresence());
    const hidden = vi
      .spyOn(document, "visibilityState", "get")
      .mockReturnValue("hidden");
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await settled();
    expect(posts.map((p) => p.body.active)).toEqual([true, false]);
    hidden.mockReturnValue("visible");
    act(() => {
      window.dispatchEvent(new Event("pageshow"));
    });
    // A page going away posts at once, without waiting for the post under
    // way.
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

  it("stops after 5 minutes without input and resumes on the next one", async () => {
    renderHook(() => usePresence());
    const tab = posts[0].body.tab;
    // Input at 2 minutes moves the end to 7 minutes.
    await act(() => vi.advanceTimersByTimeAsync(120_000));
    window.dispatchEvent(new Event("keydown"));
    await act(() => vi.advanceTimersByTimeAsync(180_000));
    expect(posts.every((p) => p.body.active)).toBe(true);
    const beats = posts.length;
    await act(() => vi.advanceTimersByTimeAsync(120_000));
    expect(posts.slice(beats).map((p) => p.body.active)).toEqual([
      true,
      true,
      true,
      true,
      true,
      false,
    ]);
    expect(posts[posts.length - 1]).toEqual({
      body: { tab, active: false },
      keepalive: true,
    });
    // Away: silent, and focus alone does not bring it back.
    const away = posts.length;
    await act(() => vi.advanceTimersByTimeAsync(600_000));
    await focus();
    expect(posts).toHaveLength(away);
    // The next input posts at once and the beat goes on.
    act(() => {
      window.dispatchEvent(new Event("pointerdown"));
    });
    expect(posts).toHaveLength(away + 1);
    expect(posts[away].body).toEqual({ tab, active: true });
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(posts).toHaveLength(away + 2);
  });

  it("posts nothing per input while in front", () => {
    renderHook(() => usePresence());
    act(() => {
      for (let i = 0; i < 50; i++) {
        window.dispatchEvent(new Event("pointermove"));
        window.dispatchEvent(new Event("wheel"));
        window.dispatchEvent(new Event("touchstart"));
      }
    });
    expect(posts).toHaveLength(1);
  });

  describe("with the server slow to answer", () => {
    // held: each request waits until the test lets it through.
    let held: (() => void)[] = [];
    beforeEach(() => {
      held = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(
          (_url: string, init: RequestInit) =>
            new Promise<Response>((resolve) => {
              posts.push({
                body: JSON.parse(String(init.body)),
                keepalive: init.keepalive === true,
              });
              held.push(() => resolve(new Response(null, { status: 204 })));
            }),
        ),
      );
    });

    async function answer() {
      held.shift()!();
      await settled();
    }

    it("sends false then true in order, the true only once the false is answered", async () => {
      renderHook(() => usePresence());
      await answer();
      await blur();
      expect(posts.map((p) => p.body.active)).toEqual([true, false]);
      // Back while the false is still under way: the true waits for it.
      await focus();
      act(() => {
        window.dispatchEvent(new Event("pointerdown"));
      });
      expect(posts.map((p) => p.body.active)).toEqual([true, false]);
      await answer();
      expect(posts.map((p) => p.body.active)).toEqual([true, false, true]);
      expect(posts[1].keepalive).toBe(true);
      expect(posts[2].keepalive).toBe(false);
    });

    it("collapses quick flips to the latest state", async () => {
      renderHook(() => usePresence());
      // The first true is under way; false, true, false wait behind it.
      await blur();
      act(() => {
        focused = true;
        window.dispatchEvent(new Event("pointerdown"));
      });
      await blur();
      expect(posts).toHaveLength(1);
      await answer();
      expect(posts.map((p) => p.body.active)).toEqual([true, false]);
      await answer();
      expect(posts).toHaveLength(2);
    });

    it("waits for no post when the page goes away", async () => {
      renderHook(() => usePresence());
      act(() => {
        window.dispatchEvent(new Event("pagehide"));
      });
      expect(posts.map((p) => p.body.active)).toEqual([true, false]);
      expect(posts[1].keepalive).toBe(true);
    });
  });

  it("does not wake for input while the page is not in front", async () => {
    renderHook(() => usePresence());
    await blur();
    act(() => {
      window.dispatchEvent(new Event("pointermove"));
    });
    expect(posts.map((p) => p.body.active)).toEqual([true, false]);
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
