import { act, renderHook, waitFor } from "@testing-library/react";

import type { SessionSummary } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch, type FetchCall } from "../test/routeFetch";
import { NOTICE_MS, useSessionActions } from "./useSessionActions";
import { useSessions } from "./useSessions";

const en = resources.en.sidebar;

const s = (id: string, over: Partial<SessionSummary> = {}): SessionSummary => ({
  id,
  projectId: "p",
  title: `Title ${id}`,
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
  lastActivityAt: "2026-11-26T10:00:00Z",
  createdAt: "2026-11-26T10:00:00Z",
  ...over,
});

const answer = (c: FetchCall) =>
  json(200, {
    summary: { ...s(c.url.split("/").pop() ?? ""), ...(c.body as object) },
    dir: "/w",
    worktrees: [],
    lastSeq: 0,
  });

const last = <T>(list: readonly T[]): T | undefined => list[list.length - 1];

// Promise callbacks (fetch answers) run inside act.
const flush = () =>
  act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });

const clean = { reachable: true, repos: [], strayFiles: 0 };

// archiveNow archives a row and lets its check answer.
async function archiveNow(
  result: { current: { actions: { archive: (id: string) => void } } },
  id: string,
) {
  act(() => result.current.actions.archive(id));
  await flush();
}

async function setup(
  routes: Parameters<typeof routeFetch>[0] = {},
  items = [s("a"), s("b", { pinned: true })],
) {
  const calls = routeFetch({
    "GET /api/sessions": json(200, { items }),
    "GET /api/projects": json(200, { items: [] }),
    "PATCH /api/sessions/a": answer,
    "PATCH /api/sessions/b": answer,
    "DELETE /api/sessions/a": json(204),
    "DELETE /api/sessions/b": json(204),
    "GET /api/sessions/a/archive-check": json(200, clean),
    "GET /api/sessions/b/archive-check": json(200, clean),
    ...routes,
  });
  const view = renderHook(() => {
    const lists = useSessions(FakeEventSource);
    return { lists, actions: useSessionActions(lists) };
  });
  await waitFor(() => expect(view.result.current.lists.loaded).toBe(true));
  // Timers from here on are the test's.
  vi.useFakeTimers();
  const one = (id: string) =>
    view.result.current.lists.sessions.find((x) => x.id === id);
  const sent = (method: string) => calls.filter((c) => c.method === method);
  return { ...view, calls, one, sent };
}

describe("useSessionActions", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("pins at once and sends the update", async () => {
    const { result, one, sent } = await setup();
    act(() => result.current.actions.pin("a", true));
    expect(one("a")).toMatchObject({ pinned: true, settled: false });
    expect(sent("PATCH")).toEqual([
      expect.objectContaining({
        url: "/api/sessions/a",
        body: { pinned: true },
      }),
    ]);
    expect(result.current.actions.notice?.text).toBe("Pinned: Title a");
    await flush();
    // The notice goes after its time.
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(result.current.actions.notice).toBeNull();
  });

  it("clears a pin when marking done, and undo restores both", async () => {
    const { result, one, sent } = await setup();
    act(() => result.current.actions.settle("b", true));
    expect(one("b")).toMatchObject({ settled: true, pinned: false });
    expect(last(sent("PATCH"))?.body).toEqual({ settled: true });
    expect(result.current.actions.notice?.text).toBe("Marked done: Title b");
    await flush();
    act(() => result.current.actions.notice?.undo?.());
    expect(one("b")).toMatchObject({ settled: false, pinned: true });
    expect(last(sent("PATCH"))?.body).toEqual({
      settled: false,
      pinned: true,
    });
    expect(result.current.actions.notice).toBeNull();
  });

  it("puts the row back and says why when the update fails", async () => {
    const { result, one } = await setup({
      "PATCH /api/sessions/a": json(503, { code: "sandbox_unavailable" }),
    });
    act(() => result.current.actions.settle("a", true));
    expect(one("a")?.settled).toBe(true);
    await flush();
    expect(one("a")?.settled).toBe(false);
    const notice = result.current.actions.notice;
    expect(notice?.error).toBe(true);
    expect(notice?.undo).toBeUndefined();
    expect(notice?.text).toBe(
      `That did not work. ${resources.en.errors.sandbox_unavailable}`,
    );
  });

  it("hides an archived row at once and sends the archive only after the wait", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    expect(one("a")).toBeUndefined();
    expect(result.current.actions.notice?.text).toBe("Archived: Title a");
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(sent("DELETE")).toHaveLength(0);
    act(() => vi.advanceTimersByTime(1));
    expect(sent("DELETE")).toEqual([
      expect.objectContaining({ url: "/api/sessions/a" }),
    ]);
    await flush();
    expect(result.current.actions.notice).toBeNull();
    // Gone from the lists, not only hidden.
    act(() => result.current.lists.unhide("a"));
    expect(one("a")).toBeUndefined();
  });

  it("sends nothing when the archive is undone in time", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    act(() => vi.advanceTimersByTime(NOTICE_MS - 100));
    act(() => result.current.actions.notice?.undo?.());
    expect(one("a")).toBeDefined();
    act(() => vi.advanceTimersByTime(NOTICE_MS * 2));
    expect(sent("DELETE")).toHaveLength(0);
    expect(result.current.actions.notice).toBeNull();
  });

  it("sends a pending archive as soon as another action comes", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    act(() => result.current.actions.pin("b", false));
    expect(sent("DELETE")).toHaveLength(1);
    expect(result.current.actions.notice?.text).toBe("Unpinned: Title b");
    await flush();
    expect(one("a")).toBeUndefined();
    // The first notice's timer is gone: the second's runs its full time.
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(result.current.actions.notice).not.toBeNull();
  });

  it("keeps a pending archive hidden through a reload", async () => {
    const { result, one } = await setup();
    await archiveNow(result, "a");
    await act(() => result.current.lists.reload());
    expect(one("a")).toBeUndefined();
  });

  it("counts not_found as archived, any other failure brings the row back", async () => {
    const { result, one } = await setup({
      "DELETE /api/sessions/a": json(404, { code: "not_found" }),
      "DELETE /api/sessions/b": json(409, { code: "sandbox_unavailable" }),
    });
    await archiveNow(result, "a");
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    await flush();
    expect(result.current.actions.notice).toBeNull();
    act(() => result.current.lists.unhide("a"));
    expect(one("a")).toBeUndefined();

    await archiveNow(result, "b");
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    await flush();
    expect(one("b")).toBeDefined();
    expect(result.current.actions.notice).toMatchObject({ error: true });
    expect(result.current.actions.notice?.text).toContain(
      en.actionFailed.split("{{")[0].trim(),
    );
  });

  it("sends a pending archive with keepalive when the page goes", async () => {
    const { result, calls } = await setup();
    const fetchSpy = vi.mocked(fetch);
    await archiveNow(result, "a");
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
    expect(last(fetchSpy.mock.calls)?.[1]).toMatchObject({
      method: "DELETE",
      keepalive: true,
    });
    // Sent once: the timer finds nothing left.
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
  });

  // hold keeps the answer to one request ("METHOD url") back until released.
  function hold(key: string) {
    const inner = vi.mocked(fetch);
    let release: (r: Response) => void = () => undefined;
    const gate = new Promise<Response>((ok) => {
      release = ok;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const answered = inner(input, init);
        const held = `${init?.method ?? "GET"} ${String(input)}` === key;
        return held ? answered.then(() => gate) : answered;
      }),
    );
    return release;
  }

  it("keeps a late archive failure until the next undo notice ends", async () => {
    const { result, one, sent } = await setup();
    const release = hold("DELETE /api/sessions/a");
    await archiveNow(result, "a");
    // The owner's next action sends a's archive; b's waits for its undo.
    await archiveNow(result, "b");
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/a"]);
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1000));
    release(json(503, { code: "sandbox_unavailable" }));
    await flush();
    // a is back, b's notice is still up and b is not sent early.
    expect(one("a")).toBeDefined();
    expect(result.current.actions.notice?.text).toBe("Archived: Title b");
    expect(result.current.actions.notice?.undo).toBeDefined();
    expect(sent("DELETE")).toHaveLength(1);
    // Its own time still holds: not cut short, not restarted.
    act(() => vi.advanceTimersByTime(999));
    expect(sent("DELETE")).toHaveLength(1);
    // b's undo still works; a's error shows once b's notice ends.
    act(() => result.current.actions.notice?.undo?.());
    expect(one("b")).toBeDefined();
    expect(result.current.actions.notice).toMatchObject({ error: true });
    expect(result.current.actions.notice?.text).toBe(
      `That did not work. ${resources.en.errors.sandbox_unavailable}`,
    );
    act(() => vi.advanceTimersByTime(NOTICE_MS * 2));
    expect(sent("DELETE")).toHaveLength(1);
    expect(result.current.actions.notice).toBeNull();
  });

  it("keeps a late pin failure until the archive's notice ends", async () => {
    const { result, one, sent } = await setup();
    const release = hold("PATCH /api/sessions/a");
    act(() => result.current.actions.pin("a", true));
    await archiveNow(result, "b");
    release(json(503, { code: "sandbox_unavailable" }));
    await flush();
    // The pin is taken back; b's archive still waits for its undo.
    expect(one("a")?.pinned).toBe(false);
    expect(result.current.actions.notice?.text).toBe("Archived: Title b");
    expect(sent("DELETE")).toHaveLength(0);
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/b"]);
    expect(result.current.actions.notice).toMatchObject({ error: true });
    await flush();
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(result.current.actions.notice).toBeNull();
  });

  it("flushes a pending archive and settles when it is sent", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    let sentOne: boolean | undefined;
    await act(async () => {
      sentOne = await result.current.actions.flush();
    });
    expect(sentOne).toBe(true);
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/a"]);
    expect(result.current.actions.notice).toBeNull();
    act(() => result.current.lists.unhide("a"));
    expect(one("a")).toBeUndefined();
    // Nothing pending: nothing sent.
    await act(async () => {
      sentOne = await result.current.actions.flush();
    });
    expect(sentOne).toBe(false);
    expect(sent("DELETE")).toHaveLength(1);
  });

  it("drops the row and its Undo when the page goes into the back/forward cache", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    act(() => {
      const e = new Event("pagehide") as PageTransitionEvent;
      Object.defineProperty(e, "persisted", { value: true });
      window.dispatchEvent(e);
    });
    // Sent with keepalive, and the restored page shows it gone.
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/a"]);
    expect(result.current.actions.notice).toBeNull();
    act(() => result.current.lists.unhide("a"));
    expect(one("a")).toBeUndefined();
    // Its timer is gone: nothing more is sent.
    act(() => vi.advanceTimersByTime(NOTICE_MS * 2));
    expect(sent("DELETE")).toHaveLength(1);
  });

  it("sends a pending archive when unmounted", async () => {
    const { result, unmount, sent } = await setup();
    await archiveNow(result, "a");
    unmount();
    expect(sent("DELETE")).toHaveLength(1);
  });

  it("archives a clean session without asking, the archive without drop", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    expect(result.current.actions.asking).toBeNull();
    expect(one("a")).toBeUndefined();
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/a"]);
  });

  it("asks before an archive that would lose work and sends the confirmed one with drop", async () => {
    const loss = {
      reachable: true,
      repos: [{ repo: "o/flow", changedFiles: 3, unpushedCommits: 2 }],
      strayFiles: 0,
    };
    const { result, one, sent } = await setup({
      "GET /api/sessions/a/archive-check": json(200, loss),
    });
    await archiveNow(result, "a");
    expect(result.current.actions.asking).toEqual({
      sessionId: "a",
      check: loss,
    });
    // Not hidden while it asks; cancel keeps it.
    expect(one("a")).toBeDefined();
    act(() => result.current.actions.cancelArchive());
    expect(result.current.actions.asking).toBeNull();
    await archiveNow(result, "a");
    act(() => result.current.actions.confirmArchive());
    expect(result.current.actions.asking).toBeNull();
    expect(one("a")).toBeUndefined();
    expect(result.current.actions.notice?.text).toBe("Archived: Title a");
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE").map((c) => c.url)).toEqual([
      "/api/sessions/a?drop=true",
    ]);
  });

  it("shows a failed check as an error and archives nothing", async () => {
    const { result, one, sent } = await setup({
      "GET /api/sessions/a/archive-check": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    await archiveNow(result, "a");
    expect(result.current.actions.asking).toBeNull();
    expect(result.current.actions.checking).toBeNull();
    expect(one("a")).toBeDefined();
    expect(result.current.actions.notice).toMatchObject({ error: true });
    expect(result.current.actions.notice?.text).toBe(
      `That did not work. ${resources.en.errors.sandbox_unavailable}`,
    );
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE")).toHaveLength(0);
  });

  it("asks for a stopped sandbox, and the keepalive archive carries drop", async () => {
    const stopped = { reachable: false, repos: [], strayFiles: 0 };
    const { result, calls } = await setup({
      "GET /api/sessions/a/archive-check": json(200, stopped),
    });
    await archiveNow(result, "a");
    expect(result.current.actions.asking).toEqual({
      sessionId: "a",
      check: stopped,
    });
    act(() => result.current.actions.confirmArchive());
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(
      calls.filter((c) => c.method === "DELETE").map((c) => c.url),
    ).toEqual(["/api/sessions/a?drop=true"]);
  });

  it("brings the row back and asks when a plain archive is refused for new work", async () => {
    const loss = { reachable: true, repos: [], strayFiles: 4 };
    const { result, one } = await setup({
      "DELETE /api/sessions/a": json(409, {
        code: "work_would_be_lost",
        archiveCheck: loss,
      }),
    });
    await archiveNow(result, "a");
    expect(one("a")).toBeUndefined();
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    await flush();
    expect(one("a")).toBeDefined();
    expect(result.current.actions.asking).toEqual({
      sessionId: "a",
      check: loss,
    });
    expect(result.current.actions.notice).toBeNull();
  });

  it("ignores a second archive of a row being checked, and a check answered after cancel", async () => {
    const loss = { reachable: true, repos: [], strayFiles: 2 };
    const { result, one, calls } = await setup({
      "GET /api/sessions/a/archive-check": json(200, loss),
    });
    const release = hold("GET /api/sessions/a/archive-check");
    await archiveNow(result, "a");
    expect(result.current.actions.checking).toBe("a");
    await archiveNow(result, "a");
    const checks = () =>
      calls.filter((c) => c.url === "/api/sessions/a/archive-check");
    expect(checks()).toHaveLength(1);
    act(() => result.current.actions.cancelArchive());
    expect(result.current.actions.checking).toBeNull();
    release(json(200, loss));
    await flush();
    // The stale answer opens nothing and hides nothing.
    expect(result.current.actions.asking).toBeNull();
    expect(one("a")).toBeDefined();
    expect(result.current.actions.notice).toBeNull();
  });

  it("counts only the newest check when another row is archived meanwhile", async () => {
    const loss = { reachable: true, repos: [], strayFiles: 2 };
    const { result, one } = await setup({
      "GET /api/sessions/a/archive-check": json(200, loss),
    });
    const release = hold("GET /api/sessions/a/archive-check");
    await archiveNow(result, "a");
    await archiveNow(result, "b");
    // b is clean: hidden with its undo.
    expect(one("b")).toBeUndefined();
    release(json(200, loss));
    await flush();
    expect(result.current.actions.asking).toBeNull();
    expect(one("a")).toBeDefined();
  });
});
