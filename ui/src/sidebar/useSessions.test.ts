import { act, renderHook, waitFor } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch } from "../test/routeFetch";
import { applyAnswer, LOG_COMMIT_MS, useSessions } from "./useSessions";

const s = (id: string): SessionSummary => ({
  id,
  projectId: "p",
  title: id,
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
});

describe("useSessions hidden sessions", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => vi.unstubAllGlobals());

  it("leaves hidden sessions out, across a reload, until unhidden or removed", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [s("a"), s("b")] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sessions).toHaveLength(2));
    const ids = () => result.current.sessions.map((x) => x.id);

    act(() => result.current.hide("a"));
    expect(ids()).toEqual(["b"]);
    // Still there to be shown where it is open.
    expect(result.current.hidden.map((x) => x.id)).toEqual(["a"]);
    // The stream reconnects: a reload must not bring it back.
    await act(() => result.current.reload());
    expect(ids()).toEqual(["b"]);
    act(() => result.current.unhide("a"));
    expect(ids()).toEqual(["a", "b"]);
    expect(result.current.hidden).toEqual([]);

    // Removed while hidden: the id leaves the set, a later session with it
    // shows.
    act(() => result.current.hide("a"));
    act(() =>
      result.current.apply({ kind: "session.removed", sessionId: "a" }),
    );
    act(() =>
      result.current.apply({
        kind: "session.updated",
        sessionId: "a",
        session: s("a"),
      }),
    );
    expect(ids()).toEqual(["b", "a"]);
    // Through the stream as well.
    act(() => result.current.hide("b"));
    expect(result.current.removedRev).toBe(0);
    act(() => {
      const es = FakeEventSource.forUrl("/api/events")[0];
      es.emit("app", { kind: "session.removed", sessionId: "b" });
    });
    // Gone for good: neither hidden nor listed; the stream's removal counts.
    expect(result.current.hidden).toEqual([]);
    expect(result.current.removedRev).toBe(1);
    expect([...result.current.removed]).toContain("b");
    act(() =>
      result.current.apply({
        kind: "session.updated",
        sessionId: "b",
        session: s("b"),
      }),
    );
    expect(ids()).toEqual(["a", "b"]);
  });

  it("takes scheduled from the list and each session.updated", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [{ ...s("a"), scheduled: true }, s("b")],
      }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sessions).toHaveLength(2));
    const scheduled = () =>
      result.current.sessions.filter((x) => x.scheduled).map((x) => x.id);
    expect(scheduled()).toEqual(["a"]);
    act(() => {
      const es = FakeEventSource.forUrl("/api/events")[0];
      es.emit("app", {
        kind: "session.updated",
        sessionId: "b",
        session: { ...s("b"), scheduled: true },
      });
      // The server leaves the field out once nothing is scheduled.
      es.emit("app", {
        kind: "session.updated",
        sessionId: "a",
        session: s("a"),
      });
    });
    expect(scheduled()).toEqual(["b"]);
  });

  it("patches pinned and settled", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [s("a")] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sessions).toHaveLength(1));
    act(() => result.current.patch("a", { pinned: true, settled: false }));
    expect(result.current.sessions[0]).toMatchObject({
      pinned: true,
      settled: false,
    });
  });
});

describe("useSessions log.recorded", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  const loaded = async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [s("a")] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    let renders = 0;
    const view = renderHook(() => {
      renders++;
      return useSessions(FakeEventSource);
    });
    await waitFor(() => expect(view.result.current.sessions).toHaveLength(1));
    // Frames from here on run on fake timers.
    vi.useFakeTimers();
    const emit = (logId: number, level: string) =>
      act(() =>
        FakeEventSource.forUrl("/api/events")[0].emit("app", {
          kind: "log.recorded",
          logId,
          level,
        }),
      );
    const tick = (ms: number) =>
      act(() => {
        vi.advanceTimersByTime(ms);
      });
    return { ...view, emit, tick, renders: () => renders };
  };

  it("counts every frame and keeps the highest warn or error id, once per window", async () => {
    const { result, emit, tick } = await loaded();
    expect(result.current.logRev).toBe(0);
    expect(result.current.logAlertId).toBe(0);
    emit(10, "INFO");
    // Nothing committed before the window ends.
    expect(result.current.logRev).toBe(0);
    tick(LOG_COMMIT_MS);
    expect(result.current.logRev).toBe(1);
    expect(result.current.logAlertId).toBe(0);
    emit(11, "WARN");
    emit(12, "INFO");
    tick(LOG_COMMIT_MS - 1);
    expect(result.current.logRev).toBe(1);
    tick(1);
    expect(result.current.logRev).toBe(3);
    expect(result.current.logAlertId).toBe(11);
    emit(13, "ERROR");
    emit(9, "ERROR");
    tick(LOG_COMMIT_MS);
    expect(result.current.logAlertId).toBe(13);
    // The lists stay as they are.
    expect(result.current.sessions.map((x) => x.id)).toEqual(["a"]);
  });

  it("renders once for a flood of frames", async () => {
    const { result, emit, tick, renders } = await loaded();
    const before = renders();
    for (let i = 1; i <= 50; i++) emit(i, i === 20 ? "WARN" : "INFO");
    expect(renders()).toBe(before);
    tick(LOG_COMMIT_MS);
    expect(renders()).toBe(before + 1);
    expect(result.current.logRev).toBe(50);
    expect(result.current.logAlertId).toBe(20);
  });

  it("drops the pending commit on unmount", async () => {
    const { emit, unmount } = await loaded();
    emit(1, "ERROR");
    expect(vi.getTimerCount()).toBe(1);
    unmount();
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("useSessions reads", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => vi.unstubAllGlobals());

  it("counts the loads whose lists were applied, only", async () => {
    let answerLate: (r: Response) => void = () => undefined;
    const late = () =>
      new Promise<Response>((resolve) => (answerLate = resolve));
    routeFetch({
      "GET /api/sessions": [
        json(200, { items: [s("a")] }),
        json(500, { code: "internal" }),
        late as unknown as () => Response,
        json(200, { items: [s("a"), s("b")] }),
      ],
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.reads).toBe(1));
    // A failed load: loaded, with an error, not counted.
    await act(() => result.current.reload());
    expect(result.current.error).not.toBeNull();
    expect(result.current.reads).toBe(1);
    // Two overlapping loads: the newer one counts, the older one's late
    // answer is dropped and does not.
    let older: Promise<void> = Promise.resolve();
    await act(async () => {
      older = result.current.reload();
      await result.current.reload();
    });
    expect(result.current.reads).toBe(2);
    await act(async () => {
      answerLate(json(200, { items: [] }));
      await older;
    });
    expect(result.current.reads).toBe(2);
    expect(result.current.sessions.map((x) => x.id)).toEqual(["a", "b"]);
  });
});

describe("useSessions sandbox", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => vi.unstubAllGlobals());

  it("loads the one sandbox and keeps it by sandbox.updated alone", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
      "GET /api/sandbox": [
        json(200, { state: "stopped" }),
        json(503, { code: "sandbox_unavailable" }),
      ],
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sandbox?.state).toBe("stopped"));
    act(() =>
      FakeEventSource.forUrl("/api/events")[0].emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "warm", busy: false },
      }),
    );
    expect(result.current.sandbox?.state).toBe("warm");
    // A frame without a sandbox changes nothing.
    act(() =>
      FakeEventSource.forUrl("/api/events")[0].emit("app", {
        kind: "sandbox.updated",
      }),
    );
    expect(result.current.sandbox?.state).toBe("warm");
    // An answer never sets it: it may be older than the stream.
    act(() =>
      result.current.apply({
        kind: "sandbox.updated",
        sandbox: { state: "setup" },
      }),
    );
    expect(result.current.sandbox?.state).toBe("warm");
    // A reload that cannot read the sandbox keeps the one known.
    await act(() => result.current.reload());
    expect(result.current.sandbox?.state).toBe("warm");
  });
});

describe("applyAnswer repos", () => {
  const repo = (id: string) => ({
    id,
    fullName: `o/${id}`,
    defaultBranch: "main",
  });
  const p = (ids: string[], name = "apps"): Project => ({
    id: "p1",
    name,
    repos: ids.map(repo),
    setup: { state: "running", repos: [] },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
    mergeGuard: true,
  });

  it("takes the repositories by their ids, not by the array", () => {
    const lists = { sessions: [], projects: [p(["a", "b"])] };
    // An answer with the same repositories (a new array) changes nothing.
    expect(
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: p(["a", "b"], "other"),
        set: ["repos"],
        was: { repos: p(["a", "b"]).repos },
      }),
    ).toBe(lists);
    // A removal's answer takes the list without it, and only the list.
    const removed = applyAnswer(lists, {
      kind: "project.updated",
      projectId: "p1",
      project: p(["a"], "other"),
      set: ["repos"],
      was: { repos: p(["a", "b"]).repos },
    });
    expect(removed.projects).toEqual([p(["a"])]);
  });

  it("keeps the stream's repositories when they changed meanwhile", () => {
    // The stream showed c added after the request was sent.
    const lists = { sessions: [], projects: [p(["a", "b", "c"])] };
    expect(
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: p(["a"]),
        set: ["repos"],
        was: { repos: p(["a", "b"]).repos },
      }),
    ).toBe(lists);
  });

  it("takes the kind an added repository sets, unless the stream changed it", () => {
    const scratch: Project = { ...p(["a"]), kind: "scratch" };
    const answer = {
      kind: "project.updated" as const,
      projectId: "p1",
      project: { ...p(["a", "b"]), kind: "standard" as const },
      set: ["repos", "kind"] as const,
      was: { repos: scratch.repos, kind: "scratch" as const },
    };
    const added = applyAnswer({ sessions: [], projects: [scratch] }, answer);
    expect(added.projects).toEqual([{ ...p(["a", "b"]), kind: "standard" }]);
    // The list's kind is no longer the one the request was sent with (the
    // stream got there first): the answer's kind is not taken over it.
    const streamed: Project = { ...p(["a", "b"]), kind: "scratch" };
    const lists = { sessions: [], projects: [streamed] };
    expect(
      applyAnswer(lists, {
        ...answer,
        was: { repos: streamed.repos, kind: "standard" },
      }),
    ).toBe(lists);
    // Neither the list nor the request knew a kind: the same, so taken.
    const unknown = applyAnswer(
      { sessions: [], projects: [p(["a"])] },
      { ...answer, was: { repos: scratch.repos, kind: undefined } },
    );
    expect(unknown.projects[0].kind).toBe("standard");
  });
});
