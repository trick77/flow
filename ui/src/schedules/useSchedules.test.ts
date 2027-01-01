import { act, renderHook, waitFor } from "@testing-library/react";

import type { Schedule } from "../api/types.gen";
import { RETRY_BASE_MS, useSessions } from "../sidebar/useSessions";
import { FakeEventSource } from "../test/fakeEventSource";
import { json, routeFetch } from "../test/routeFetch";
import { run, schedule, target } from "../test/schedules";
import {
  applyScheduleAnswer,
  applyScheduleEvent,
  useSchedules,
} from "./useSchedules";

const updated = (s: Schedule) => ({
  kind: "schedule.updated" as const,
  schedule: s,
  scheduleId: s.id,
});

describe("applyScheduleEvent", () => {
  it("replaces a known schedule, adds a new one and removes by id", () => {
    const a = schedule({ id: "a" });
    const b = schedule({ id: "b" });
    const a2 = { ...a, name: "renamed" };
    expect(applyScheduleEvent([a, b], updated(a2))).toEqual([a2, b]);
    expect(applyScheduleEvent([a], updated(b))).toEqual([a, b]);
    expect(
      applyScheduleEvent([a, b], { kind: "schedule.removed", scheduleId: "a" }),
    ).toEqual([b]);
  });
});

describe("applyScheduleAnswer", () => {
  const last = run("r1", [target()]);
  const known = schedule({
    running: true,
    lastRun: last,
    unacknowledged: 2,
    updatedAt: "2026-11-26T10:00:00Z",
  });

  it("takes the answer but keeps what the runs changed", () => {
    const answer = schedule({
      enabled: false,
      updatedAt: "2026-11-26T10:00:05Z",
    });
    expect(applyScheduleAnswer([known], updated(answer))).toEqual([
      { ...answer, running: true, lastRun: last, unacknowledged: 2 },
    ]);
  });

  // Flow turned the schedule off after the owner's edit was read: the
  // server's disable carries a later updatedAt than the edit's answer.
  it("does not switch a schedule back on that Flow turned off meanwhile", () => {
    const disabled = schedule({
      enabled: false,
      disabledReason: "failures",
      updatedAt: "2026-11-26T10:00:05.001Z",
    });
    const answer = schedule({
      enabled: true,
      updatedAt: "2026-11-26T10:00:05Z",
    });
    const list = [disabled];
    expect(applyScheduleAnswer(list, updated(answer))).toBe(list);
  });
});

describe("useSchedules", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  const items = (...list: Schedule[]) => json(200, { items: list });

  it("loads on mount and again on every open, and follows the app stream", async () => {
    const a = schedule({ id: "a" });
    const b = schedule({ id: "b" });
    const calls = routeFetch({
      "GET /api/schedules": [items(a), items(a, b)],
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    // The app's wiring: the schedules follow the stream useSessions holds.
    const { result } = renderHook(() => {
      const schedules = useSchedules();
      useSessions(FakeEventSource, schedules.follower);
      return schedules;
    });
    await waitFor(() => expect(result.current.schedules).toEqual([a]));
    const stream = FakeEventSource.forUrl("/api/events")[0];
    act(() =>
      stream.emit("app", { kind: "schedule.removed", scheduleId: "a" }),
    );
    expect(result.current.schedules).toEqual([]);
    const loads = () => calls.filter((c) => c.url === "/api/schedules").length;
    const before = loads();
    act(() => stream.open());
    await waitFor(() => expect(result.current.schedules).toEqual([a, b]));
    expect(loads()).toBe(before + 1);
  });

  it("keeps a change that arrives while a load is under way", async () => {
    let answer!: (r: Response) => void;
    const slow = new Promise<Response>((res) => (answer = res));
    const a = schedule({ id: "a" });
    vi.stubGlobal(
      "fetch",
      vi.fn(() => slow),
    );
    const { result } = renderHook(() => useSchedules());
    const renamed = {
      ...a,
      name: "renamed",
      updatedAt: "2026-11-27T10:00:00Z",
    };
    act(() => result.current.follower.onEvent(updated(renamed)));
    // The list answered is older than the frame.
    await act(async () => answer(items(a)));
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.schedules).toEqual([renamed]);
  });

  it("does not list a removed schedule again on a late answer", async () => {
    const a = schedule({ id: "a" });
    routeFetch({ "GET /api/schedules": items(a) });
    const { result } = renderHook(() => useSchedules());
    await waitFor(() => expect(result.current.schedules).toEqual([a]));
    act(() =>
      result.current.follower.onEvent({
        kind: "schedule.removed",
        scheduleId: "a",
      }),
    );
    act(() => result.current.apply(updated({ ...a, name: "renamed" })));
    expect(result.current.schedules).toEqual([]);
    // One created here is unknown too, but listed.
    const b = schedule({ id: "b" });
    act(() => result.current.apply(updated(b)));
    expect(result.current.schedules).toEqual([b]);
  });

  it("says when the list could not be loaded, and recovers on the next load", async () => {
    vi.useFakeTimers();
    const a = schedule({ id: "a" });
    routeFetch({
      "GET /api/schedules": [
        json(503, { code: "sandbox_unavailable" }),
        items(a),
      ],
    });
    const { result } = renderHook(() => useSchedules());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.loaded).toBe(true);
    expect(result.current.error).toBe("sandbox_unavailable");
    await act(() => result.current.reload());
    expect(result.current.error).toBeNull();
    expect(result.current.schedules).toEqual([a]);
  });

  it("keeps the error over a change only while no list was read", async () => {
    vi.useFakeTimers();
    const a = schedule({ id: "a" });
    const b = schedule({ id: "b" });
    const failed = json(503, { code: "internal" });
    routeFetch({ "GET /api/schedules": [failed, items(a, b), failed] });
    const { result } = renderHook(() => useSchedules());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onEvent(updated(a)));
    expect(result.current.error).toBe("internal");
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.error).toBeNull();
    expect(result.current.schedules).toEqual([a, b]);

    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).toBe("internal");
    act(() => result.current.follower.onEvent(updated(a)));
    expect(result.current.error).toBeNull();
  });

  it("tries a load again that failed on reopen", async () => {
    vi.useFakeTimers();
    const a = schedule({ id: "a" });
    routeFetch({
      "GET /api/schedules": [
        items(),
        json(503, { code: "internal" }),
        items(a),
      ],
    });
    const { result } = renderHook(() => useSchedules());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).toBe("internal");
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.error).toBeNull();
    expect(result.current.schedules).toEqual([a]);
  });
});
