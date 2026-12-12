import { act, renderHook } from "@testing-library/react";

import { usePresence } from "./usePresence";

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

async function settled() {
  await act(() => vi.advanceTimersByTimeAsync(0));
}

describe("usePresence", () => {
  it("posts at once, then every 20 s while in front", async () => {
    renderHook(() => usePresence());
    expect(posts).toHaveLength(1);
    expect(posts[0].body.active).toBe(true);
    expect(posts[0].body.tab).toMatch(/^[A-Za-z0-9_-]{16}$/);
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(posts).toHaveLength(2);
  });

  it("posts inactive once on blur, with keepalive, and active again on focus", async () => {
    renderHook(() => usePresence());
    const tab = posts[0].body.tab;
    focused = false;
    act(() => {
      window.dispatchEvent(new Event("blur"));
    });
    await settled();
    expect(posts[1]).toEqual({ body: { tab, active: false }, keepalive: true });
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(posts).toHaveLength(2);
    focused = true;
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await settled();
    expect(posts[2].body).toEqual({ tab, active: true });
  });

  it("stops after 5 minutes without input", async () => {
    renderHook(() => usePresence());
    await act(() => vi.advanceTimersByTimeAsync(300_000));
    expect(posts[posts.length - 1].body.active).toBe(false);
    const away = posts.length;
    await act(() => vi.advanceTimersByTimeAsync(600_000));
    expect(posts).toHaveLength(away);
  });
});
