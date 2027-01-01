import { act, renderHook, waitFor } from "@testing-library/react";

import type { Signal } from "../api/types.gen";
import { RETRY_BASE_MS, useSessions } from "../sidebar/useSessions";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch } from "../test/routeFetch";
import { signal } from "../test/signals";
import { signalAttention } from "./parts";
import { applySignalEvent, useSignals } from "./useSignals";

const updated = (s: Signal) => ({
  kind: "signal.updated" as const,
  signal: s,
  signalId: s.id,
});

describe("applySignalEvent", () => {
  it("replaces a known signal, adds a new one by its time and removes by id", () => {
    const a = signal({ id: "a", createdAt: "2026-12-19T13:42:00Z" });
    const b = signal({ id: "b", createdAt: "2026-12-19T14:05:00Z" });
    const a2 = { ...a, summary: "Fixed and deployed." };
    expect(applySignalEvent([a, b], updated(a2))).toEqual([a2, b]);
    // The newest push stands first.
    expect(applySignalEvent([b], updated(a))).toEqual([b, a]);
    expect(
      applySignalEvent([a, b], { kind: "signal.removed", signalId: "a" }),
    ).toEqual([b]);
    expect(applySignalEvent([a], { kind: "log.recorded" })).toEqual([a]);
  });
});

describe("signalAttention", () => {
  it("counts the signals that wait for the owner", () => {
    expect(signalAttention([])).toBe(0);
    expect(
      signalAttention([
        signal({ id: "a", attention: true }),
        signal({ id: "b", status: "failed" }),
        signal({ id: "c", attention: true }),
      ]),
    ).toBe(2);
  });
});

describe("useSignals", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  const items = (...list: Signal[]) => json(200, { items: list });

  it("loads on mount and again on every open, and follows the app stream", async () => {
    const a = signal({ id: "a" });
    const b = signal({ id: "b" });
    const calls = routeFetch({
      "GET /api/signals": [items(a), items(a, b)],
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    // The app's wiring: the signals follow the stream useSessions holds.
    const { result } = renderHook(() => {
      const signals = useSignals();
      useSessions(FakeEventSource, signals.follower);
      return signals;
    });
    await waitFor(() => expect(result.current.signals).toEqual([a]));
    const stream = FakeEventSource.forUrl("/api/events")[0];
    act(() => stream.emit("app", { kind: "signal.removed", signalId: "a" }));
    expect(result.current.signals).toEqual([]);
    const loads = () =>
      calls.filter((c) => c.url === "/api/signals?filter=all").length;
    const before = loads();
    act(() => stream.open());
    await waitFor(() => expect(result.current.signals).toEqual([a, b]));
    expect(loads()).toBe(before + 1);
  });

  it("keeps a change that arrives while a load is under way", async () => {
    let answer!: (r: Response) => void;
    const slow = new Promise<Response>((res) => (answer = res));
    const a = signal({ id: "a" });
    vi.stubGlobal(
      "fetch",
      vi.fn(() => slow),
    );
    const { result } = renderHook(() => useSignals());
    const named = {
      ...a,
      summary: "Merged, awaiting release.",
      createdAt: "2026-12-19T15:00:00Z",
    };
    act(() => result.current.follower.onEvent(updated(named)));
    // The list answered is older than the frame.
    await act(async () => answer(items(a)));
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.signals).toEqual([named]);
  });

  it("says when the list could not be loaded, and recovers on the next load", async () => {
    vi.useFakeTimers();
    const a = signal({ id: "a" });
    routeFetch({
      "GET /api/signals": [
        json(503, { code: "sandbox_unavailable" }),
        items(a),
      ],
    });
    const { result } = renderHook(() => useSignals());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.loaded).toBe(true);
    expect(result.current.error).toBe("sandbox_unavailable");
    await act(() => result.current.reload());
    expect(result.current.error).toBeNull();
    expect(result.current.signals).toEqual([a]);
  });

  it("keeps the error over a change only while no list was read", async () => {
    vi.useFakeTimers();
    const a = signal({ id: "a", createdAt: "2026-12-19T14:05:00Z" });
    const b = signal({ id: "b", createdAt: "2026-12-19T13:42:00Z" });
    const failed = json(503, { code: "internal" });
    routeFetch({ "GET /api/signals": [failed, items(a, b), failed] });
    const { result } = renderHook(() => useSignals());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onEvent(updated(a)));
    expect(result.current.error).toBe("internal");
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.error).toBeNull();
    expect(result.current.signals).toEqual([a, b]);

    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).toBe("internal");
    act(() => result.current.follower.onEvent(updated(a)));
    expect(result.current.error).toBeNull();
  });

  it("tries a load again that failed on reopen", async () => {
    vi.useFakeTimers();
    const a = signal({ id: "a" });
    routeFetch({
      "GET /api/signals": [items(), json(503, { code: "internal" }), items(a)],
    });
    const { result } = renderHook(() => useSignals());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).toBe("internal");
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.error).toBeNull();
    expect(result.current.signals).toEqual([a]);
  });
});
