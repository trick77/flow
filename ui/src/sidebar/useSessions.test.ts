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

  it("keeps the highest warn or error log id, once per window", async () => {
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
    expect(result.current.logAlertId).toBe(11);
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
    mergeGuard: true,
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
