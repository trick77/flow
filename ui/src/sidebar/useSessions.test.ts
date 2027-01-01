import { act, renderHook, waitFor } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch } from "../test/routeFetch";
import {
  applyAnswer,
  LOG_COMMIT_MS,
  RETRY_BASE_MS,
  useSessions,
} from "./useSessions";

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

describe("useSessions", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("leaves hidden sessions out, across a reload, until unhidden", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [s("a"), s("b")] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sessions).toHaveLength(2));
    const ids = () => result.current.sessions.map((x) => x.id);

    act(() => result.current.hide("a"));
    expect(ids()).toEqual(["b"]);
    // The stream reconnects: a reload must not bring it back.
    await act(() => result.current.reload());
    expect(ids()).toEqual(["b"]);
    act(() => result.current.unhide("a"));
    expect(ids()).toEqual(["a", "b"]);
  });

  it("loads once on mount though the stream opens while the load is out", async () => {
    let answer: (r: Response) => void = () => undefined;
    const calls = routeFetch({
      "GET /api/sessions": [
        (() =>
          new Promise<Response>(
            (resolve) => (answer = resolve),
          )) as unknown as () => Response,
        json(200, { items: [s("a"), s("b")] }),
      ],
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    const loads = () => calls.filter((c) => c.url === "/api/sessions").length;
    await waitFor(() => expect(loads()).toBe(1));
    act(() => FakeEventSource.forUrl("/api/events")[0].open());
    await act(async () => answer(json(200, { items: [s("a")] })));
    await waitFor(() => expect(result.current.reads).toBe(1));
    expect(loads()).toBe(1);
    // A later open (a reconnect) loads again.
    act(() => FakeEventSource.forUrl("/api/events")[0].open());
    await waitFor(() => expect(result.current.reads).toBe(2));
    expect(loads()).toBe(2);
  });

  it("keeps a change that arrives while a load is under way", async () => {
    let answer: (r: Response) => void = () => undefined;
    const calls = routeFetch({
      "GET /api/sessions": (() =>
        new Promise<Response>(
          (resolve) => (answer = resolve),
        )) as unknown as () => Response,
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/sessions")).toBe(true),
    );
    act(() =>
      FakeEventSource.forUrl("/api/events")[0].emit("app", {
        kind: "session.updated",
        session: { ...s("a"), title: "new" },
      }),
    );
    // The answer was made before the change.
    await act(async () =>
      answer(json(200, { items: [{ ...s("a"), title: "old" }] })),
    );
    await waitFor(() => expect(result.current.reads).toBe(1));
    expect(result.current.sessions.map((x) => x.title)).toEqual(["new"]);
  });

  it("tries a failed load again after a wait, and no more once unmounted", async () => {
    vi.useFakeTimers();
    const calls = routeFetch({
      "GET /api/sessions": [
        json(500, { error: "internal" }),
        json(500, { error: "internal" }),
        json(200, { items: [s("a")] }),
      ],
      "GET /api/projects": json(200, { items: [] }),
    });
    const loads = () => calls.filter((c) => c.url === "/api/sessions").length;
    const { result, unmount } = renderHook(() => useSessions(FakeEventSource));
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).not.toBeNull();
    expect(loads()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(loads()).toBe(2);
    // The wait doubles.
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(loads()).toBe(2);
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(loads()).toBe(3);
    expect(result.current.error).toBeNull();
    expect(result.current.sessions.map((x) => x.id)).toEqual(["a"]);

    routeFetch({
      "GET /api/sessions": json(500, { error: "internal" }),
      "GET /api/projects": json(200, { items: [] }),
    });
    await act(() => result.current.reload());
    unmount();
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(vi.getTimerCount()).toBe(0);
  });

  it.each(["projects", "sandbox"])(
    "tries again when only the read of %s failed",
    async (failing) => {
      vi.useFakeTimers();
      const project = { id: "p", name: "n" } as Project;
      const before = {
        projects: json(200, { items: [] }),
        sandbox: json(200, { state: "warm" }),
      };
      const after = {
        projects: json(200, { items: [project] }),
        sandbox: json(200, { state: "stopped" }),
      };
      const answers = (part: "projects" | "sandbox") =>
        part === failing
          ? [before[part], json(503, { code: "internal" }), after[part]]
          : before[part];
      const calls = routeFetch({
        "GET /api/sessions": json(200, { items: [s("a")] }),
        "GET /api/projects": answers("projects"),
        "GET /api/sandbox": answers("sandbox"),
      });
      const loads = () => calls.filter((c) => c.url === "/api/sessions").length;
      const { result } = renderHook(() => useSessions(FakeEventSource));
      await act(() => vi.advanceTimersByTimeAsync(0));
      await act(() => result.current.reload());
      // The session list is applied, the failed part keeps its old value.
      expect(result.current.sessions.map((x) => x.id)).toEqual(["a"]);
      expect(result.current.projects).toEqual([]);
      expect(result.current.sandbox?.state).toBe("warm");

      await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
      expect(loads()).toBe(3);
      expect({
        projects: result.current.projects,
        sandbox: result.current.sandbox?.state,
      }).toEqual(
        failing === "projects"
          ? { projects: [project], sandbox: "warm" }
          : { projects: [], sandbox: "stopped" },
      );
      // All read: no retry is left.
      await act(() => vi.advanceTimersByTimeAsync(60_000));
      expect(loads()).toBe(3);
    },
  );

  it("counts log frames once per window", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [s("a")] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.sessions).toHaveLength(1));
    vi.useFakeTimers();
    act(() => {
      const es = FakeEventSource.forUrl("/api/events")[0];
      es.emit("app", { kind: "log.recorded", logId: 11, level: "WARN" });
      es.emit("app", { kind: "log.recorded", logId: 12, level: "INFO" });
    });
    expect(result.current.logRev).toBe(0);
    act(() => {
      vi.advanceTimersByTime(LOG_COMMIT_MS);
    });
    expect(result.current.logRev).toBe(2);
  });

  it("drops an older load's late answer", async () => {
    let answerLate: (r: Response) => void = () => undefined;
    const late = () =>
      new Promise<Response>((resolve) => (answerLate = resolve));
    routeFetch({
      "GET /api/sessions": [
        json(200, { items: [s("a")] }),
        late as unknown as () => Response,
        json(200, { items: [s("a"), s("b")] }),
      ],
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.reads).toBe(1));
    let older: Promise<void> = Promise.resolve();
    await act(async () => {
      older = result.current.reload();
      await result.current.reload();
    });
    await act(async () => {
      answerLate(json(200, { items: [] }));
      await older;
    });
    expect(result.current.reads).toBe(2);
    expect(result.current.sessions.map((x) => x.id)).toEqual(["a", "b"]);
  });

  it("does not list a removed session or project again on a late answer", async () => {
    const p = { id: "p", name: "old", repos: [] as unknown } as Project;
    routeFetch({
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [p] }),
      "GET /api/sandbox": json(200, { state: "warm" }),
    });
    const { result } = renderHook(() => useSessions(FakeEventSource));
    await waitFor(() => expect(result.current.projects).toEqual([p]));
    const stream = FakeEventSource.forUrl("/api/events")[0];
    const answer = (id: string) =>
      act(() =>
        result.current.apply({
          kind: "session.updated",
          session: s(id),
          sessionId: id,
        }),
      );
    act(() => stream.emit("app", { kind: "session.removed", sessionId: "a" }));
    answer("a");
    expect(result.current.sessions).toEqual([]);
    answer("b");
    expect(result.current.sessions.map((x) => x.id)).toEqual(["b"]);

    act(() => stream.emit("app", { kind: "project.removed", projectId: "p" }));
    act(() =>
      result.current.apply({
        kind: "project.updated",
        project: { ...p, name: "new" },
        projectId: "p",
        set: ["name"],
        was: { name: "old" },
      }),
    );
    expect(result.current.projects).toEqual([]);
  });

  it("keeps the sandbox by sandbox.updated alone, never by an answer", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
      "GET /api/sandbox": json(200, { state: "stopped" }),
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
    // An answer may be older than the stream.
    act(() =>
      result.current.apply({
        kind: "sandbox.updated",
        sandbox: { state: "setup" },
      }),
    );
    expect(result.current.sandbox?.state).toBe("warm");
  });
});

describe("applyAnswer repos", () => {
  const p = (ids: string[]): Project => ({
    id: "p1",
    name: "apps",
    repos: ids.map((id) => ({
      id,
      fullName: `o/${id}`,
      defaultBranch: "main",
    })),
    setup: { state: "running", repos: [] },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
    mcpServerIds: [],
  });

  it("takes a removal's repositories unless the stream changed them meanwhile", () => {
    const answer = {
      kind: "project.updated" as const,
      projectId: "p1",
      project: p(["a"]),
      set: ["repos" as const],
      was: { repos: p(["a", "b"]).repos },
    };
    const removed = applyAnswer(
      { sessions: [], projects: [p(["a", "b"])] },
      answer,
    );
    expect(removed.projects).toEqual([p(["a"])]);
    // The stream showed c added after the request was sent.
    const lists = { sessions: [], projects: [p(["a", "b", "c"])] };
    expect(applyAnswer(lists, answer)).toBe(lists);
  });
});
