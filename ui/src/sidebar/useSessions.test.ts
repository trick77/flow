import { act, renderHook, waitFor } from "@testing-library/react";

import type { SessionSummary } from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch } from "../test/routeFetch";
import { useSessions } from "./useSessions";

const s = (id: string): SessionSummary => ({
  id,
  projectId: "p",
  title: id,
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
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
    act(() =>
      result.current.apply({
        kind: "session.updated",
        sessionId: "b",
        session: s("b"),
      }),
    );
    expect(ids()).toEqual(["a", "b"]);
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
