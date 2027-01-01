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
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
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

// The error notice of a request the sandbox could not take.
const failure = {
  title: resources.en.notify.actionFailed,
  body: resources.en.errors.sandbox_unavailable,
  icon: "alert",
  error: true,
};

// The notice of an archive with its undo.
const archived = (id: string) => ({
  title: en.noticeArchived,
  body: `Title ${id}`,
  icon: "archive",
  undo: expect.any(Function) as unknown,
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

async function setup(routes: Parameters<typeof routeFetch>[0] = {}) {
  const calls = routeFetch({
    "GET /api/sessions": json(200, {
      items: [s("a"), s("b", { pinned: true })],
    }),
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
    expect(result.current.actions.notice).toMatchObject({
      title: en.noticePinned,
      body: "Title a",
    });
    await flush();
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(result.current.actions.notice).toBeNull();
  });

  it("clears a pin when marking done, and undo restores both", async () => {
    const { result, one, sent } = await setup();
    act(() => result.current.actions.settle("b", true));
    expect(one("b")).toMatchObject({ settled: true, pinned: false });
    expect(last(sent("PATCH"))?.body).toEqual({ settled: true });
    await flush();
    act(() => result.current.actions.notice?.undo?.());
    expect(one("b")).toMatchObject({ settled: false, pinned: true });
    expect(last(sent("PATCH"))?.body).toEqual({
      settled: false,
      pinned: true,
    });
  });

  it("puts the row back and says why when the update fails", async () => {
    const { result, one } = await setup({
      "PATCH /api/sessions/a": json(503, { code: "sandbox_unavailable" }),
    });
    act(() => result.current.actions.settle("a", true));
    expect(one("a")?.settled).toBe(true);
    await flush();
    expect(one("a")?.settled).toBe(false);
    expect(result.current.actions.notice).toMatchObject(failure);
  });

  describe("a change that fails late", () => {
    // held is a route whose answer the test gives later.
    const held = () => {
      let end!: (r: Response) => void;
      const gate = new Promise<Response>((r) => (end = r));
      return {
        route: (() => gate) as unknown as () => Response,
        fail: async () => {
          end(json(502, { code: "internal" }));
          await flush();
        },
      };
    };

    it("leaves what the stream said since", async () => {
      const first = held();
      const { result, one } = await setup({
        "PATCH /api/sessions/a": first.route,
      });
      act(() => result.current.actions.pin("a", true));
      act(() =>
        FakeEventSource.forUrl("/api/events")[0].emit("app", {
          kind: "session.updated",
          sessionId: "a",
          session: s("a", { pinned: true }),
        }),
      );
      await first.fail();
      expect(result.current.actions.notice).toMatchObject({ error: true });
      expect(one("a")?.pinned).toBe(true);
    });

    it("leaves a later change, whose own failure brings back the first value", async () => {
      const first = held();
      const second = held();
      const { result, one } = await setup({
        "PATCH /api/sessions/a": [first.route, second.route],
      });
      act(() => result.current.actions.pin("a", true));
      act(() => result.current.actions.settle("a", true));
      await first.fail();
      expect(one("a")).toMatchObject({ pinned: false, settled: true });
      await second.fail();
      expect(one("a")).toMatchObject({ pinned: false, settled: false });
    });
  });

  it("renames with the title the server kept", async () => {
    const { result, one, sent } = await setup({
      "PATCH /api/sessions/a": json(200, {
        summary: s("a", { title: "Kept" }),
        dir: "/w",
        worktrees: [],
        lastSeq: 0,
      }),
    });
    act(() => result.current.actions.rename("a", "Asked"));
    expect(last(sent("PATCH"))?.body).toEqual({ title: "Asked" });
    await flush();
    expect(one("a")?.title).toBe("Kept");
  });

  it("hides an archived row at once and sends the archive only after the wait", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    expect(one("a")).toBeUndefined();
    expect(result.current.actions.notice).toMatchObject(archived("a"));
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(sent("DELETE")).toHaveLength(0);
    act(() => vi.advanceTimersByTime(1));
    expect(sent("DELETE")).toEqual([
      expect.objectContaining({ url: "/api/sessions/a" }),
    ]);
  });

  it("sends nothing when the archive is undone in time", async () => {
    const { result, one, sent } = await setup();
    await archiveNow(result, "a");
    act(() => result.current.actions.notice?.undo?.());
    expect(one("a")).toBeDefined();
    act(() => vi.advanceTimersByTime(NOTICE_MS * 2));
    expect(sent("DELETE")).toHaveLength(0);
  });

  it("sends a pending archive with keepalive when the page goes", async () => {
    const { result, sent } = await setup();
    const fetchSpy = vi.mocked(fetch);
    await archiveNow(result, "a");
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(sent("DELETE")).toHaveLength(1);
    expect(last(fetchSpy.mock.calls)?.[1]).toMatchObject({
      method: "DELETE",
      keepalive: true,
    });
    // Sent once: the timer finds nothing left.
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE")).toHaveLength(1);
  });

  it("hides a build's whole group at once, one undo, one request", async () => {
    const { result, one, sent } = await setup({
      "GET /api/sessions": json(200, {
        items: [
          s("g", { role: "orchestrator", specId: "sp" }),
          s("sp", { kind: "spec", builtBy: "g" }),
          s("rv", {
            kind: "spec",
            revisionOf: "g",
            revisionSentAt: "2026-11-26T11:00:00Z",
          }),
          s("c", { parentId: "g" }),
          s("other"),
        ],
      }),
      "GET /api/sessions/sp/archive-check": json(200, clean),
      "DELETE /api/sessions/sp": json(204),
    });
    const gone = () => ["g", "sp", "rv"].filter((id) => !one(id));
    await archiveNow(result, "sp");
    expect(gone()).toEqual(["g", "sp", "rv"]);
    expect(one("other")).toBeDefined();
    expect(result.current.actions.notice).toMatchObject({
      title: en.noticeArchived,
      body: "Title g with 3 sessions",
    });
    act(() => result.current.actions.notice?.undo?.());
    expect(gone()).toEqual([]);
    await archiveNow(result, "sp");
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    await flush();
    expect(sent("DELETE").map((c) => c.url)).toEqual(["/api/sessions/sp"]);
    expect(gone()).toEqual(["g", "sp", "rv"]);
    expect(result.current.lists.hidden).toEqual([]);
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
    expect(one("a")).toBeUndefined();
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
    expect(one("a")).toBeDefined();
    expect(result.current.actions.notice).toMatchObject(failure);
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(sent("DELETE")).toHaveLength(0);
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
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    await flush();
    expect(one("a")).toBeDefined();
    expect(result.current.actions.asking).toEqual({
      sessionId: "a",
      check: loss,
    });
  });

  it("ignores a check answered after cancel", async () => {
    const loss = { reachable: true, repos: [], strayFiles: 2 };
    const { result, one } = await setup();
    // Holds the check's answer back until released.
    let release: (r: Response) => void = () => undefined;
    const gate = new Promise<Response>((ok) => {
      release = ok;
    });
    const inner = vi.mocked(fetch);
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
        String(input) === "/api/sessions/a/archive-check"
          ? inner(input, init).then(() => gate)
          : inner(input, init),
      ),
    );
    await archiveNow(result, "a");
    act(() => result.current.actions.cancelArchive());
    release(json(200, loss));
    await flush();
    // The stale answer opens nothing and hides nothing.
    expect(result.current.actions.asking).toBeNull();
    expect(one("a")).toBeDefined();
  });

  it("tidies like a mark done, but never over an archive's undo", async () => {
    const { result, one, sent } = await setup();
    act(() => result.current.actions.tidy("a"));
    expect(one("a")).toMatchObject({ settled: true });
    expect(result.current.actions.notice).toMatchObject({
      title: en.noticeSettled,
      body: "Title a",
    });
    act(() => result.current.actions.notice?.undo?.());
    expect(one("a")).toMatchObject({ settled: false });
    await flush();
    expect(sent("PATCH").map((c) => c.body)).toEqual([
      { settled: true },
      { settled: false },
    ]);

    await archiveNow(result, "b");
    expect(result.current.actions.notice).toMatchObject(archived("b"));
    act(() => result.current.actions.tidy("a"));
    expect(one("a")).toMatchObject({ settled: false });
    expect(result.current.actions.notice).toMatchObject(archived("b"));
    expect(sent("DELETE")).toHaveLength(0);
  });

  it("puts a tidied row the server refuses back without a word", async () => {
    const { result, one } = await setup({
      "PATCH /api/sessions/a": json(409, { error: { code: "conflict" } }),
    });
    act(() => {
      result.current.actions.tidy("a");
    });
    expect(one("a")).toMatchObject({ settled: true });
    await flush();
    expect(one("a")).toMatchObject({ settled: false });
    expect(result.current.actions.notice).toBeNull();
  });
});
