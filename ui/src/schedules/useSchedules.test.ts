import { act, renderHook, waitFor } from "@testing-library/react";

import type { Schedule } from "../api/types.gen";
import { useSessions } from "../sidebar/useSessions";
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
  const a = schedule({ id: "a" });
  const b = schedule({ id: "b" });

  it("replaces a known schedule and adds a new one at the end", () => {
    const a2 = { ...a, name: "renamed" };
    expect(applyScheduleEvent([a, b], updated(a2))).toEqual([a2, b]);
    expect(applyScheduleEvent([a], updated(b))).toEqual([a, b]);
  });

  it("removes by id and leaves other frames alone", () => {
    expect(
      applyScheduleEvent([a, b], { kind: "schedule.removed", scheduleId: "a" }),
    ).toEqual([b]);
    const list = [a, b];
    expect(
      applyScheduleEvent(list, { kind: "session.removed", sessionId: "a" }),
    ).toBe(list);
    expect(applyScheduleEvent(list, { kind: "schedule.updated" })).toBe(list);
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

  it("drops an answer older than what the stream has shown", () => {
    const list = [known];
    const stale = schedule({ name: "old", updatedAt: "2026-11-26T09:59:59Z" });
    expect(applyScheduleAnswer(list, updated(stale))).toBe(list);
  });

  // Flow turned the schedule off after the owner's edit was read: the
  // server's disable carries a later updatedAt than the edit's answer.
  it("does not switch a schedule back on that Flow turned off meanwhile", () => {
    const disabled = schedule({
      enabled: false,
      disabledReason: "failures",
      nextRunAt: undefined,
      updatedAt: "2026-11-26T10:00:05.001Z",
    });
    const answer = schedule({
      name: "Renamed",
      enabled: true,
      updatedAt: "2026-11-26T10:00:05Z",
    });
    const list = [disabled];
    expect(applyScheduleAnswer(list, updated(answer))).toBe(list);
  });

  it("adds an unknown schedule and removes one", () => {
    const made = schedule({ id: "new" });
    expect(applyScheduleAnswer([known], updated(made))).toEqual([known, made]);
    expect(
      applyScheduleAnswer([known], {
        kind: "schedule.removed",
        scheduleId: "sc1",
      }),
    ).toEqual([]);
  });
});

describe("useSchedules", () => {
  beforeEach(() => FakeEventSource.reset());
  afterEach(() => vi.unstubAllGlobals());

  const LIST = "GET /api/schedules";
  const items = (...list: Schedule[]) => json(200, { items: list });

  // The app's wiring: the schedules follow the stream useSessions holds.
  function renderBoth() {
    return renderHook(() => {
      const schedules = useSchedules();
      useSessions(FakeEventSource, schedules.follower);
      return schedules;
    });
  }
  const stream = () => FakeEventSource.forUrl("/api/events")[0];

  it("loads on mount and follows the app stream's frames", async () => {
    const a = schedule({ id: "a" });
    const calls = routeFetch({
      [LIST]: items(a),
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderBoth();
    expect(result.current.loaded).toBe(false);
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.schedules).toEqual([a]);
    expect(result.current.error).toBeNull();
    // One stream for both.
    expect(FakeEventSource.forUrl("/api/events")).toHaveLength(1);

    const b = schedule({ id: "b", unacknowledged: 1 });
    act(() => stream().emit("app", updated(b)));
    expect(result.current.schedules).toEqual([a, b]);
    act(() =>
      stream().emit("app", { kind: "schedule.removed", scheduleId: "a" }),
    );
    expect(result.current.schedules).toEqual([b]);
    expect(calls.filter((c) => c.url === "/api/schedules")).toHaveLength(1);
  });

  it("loads again on every open of the stream", async () => {
    const a = schedule({ id: "a" });
    const b = schedule({ id: "b" });
    const calls = routeFetch({
      [LIST]: [items(a), items(a, b)],
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderBoth();
    await waitFor(() => expect(result.current.schedules).toEqual([a]));
    const loads = () => calls.filter((c) => c.url === "/api/schedules").length;
    const before = loads();
    // A reconnect: what was missed in between is in the new list.
    act(() => stream().open());
    await waitFor(() => expect(loads()).toBeGreaterThanOrEqual(before + 1));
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
    act(() =>
      result.current.follower.onEvent({
        kind: "schedule.removed",
        scheduleId: "b",
      }),
    );
    // The list answered is older than both frames.
    await act(async () => answer(items(a, schedule({ id: "b" }))));
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.schedules).toEqual([renamed]);
  });

  it("takes the owner's own answer at once, never over a newer state", async () => {
    const a = schedule({ id: "a", updatedAt: "2026-11-26T10:00:00Z" });
    routeFetch({ [LIST]: items(a) });
    const { result } = renderHook(() => useSchedules());
    await waitFor(() => expect(result.current.loaded).toBe(true));
    const paused = { ...a, enabled: false, updatedAt: "2026-11-26T10:00:01Z" };
    act(() => result.current.apply(updated(paused)));
    expect(result.current.schedules).toEqual([paused]);
    act(() => result.current.apply(updated(a)));
    expect(result.current.schedules).toEqual([paused]);
    act(() =>
      result.current.apply({ kind: "schedule.removed", scheduleId: "a" }),
    );
    expect(result.current.schedules).toEqual([]);
  });

  it("says when the list could not be loaded, and recovers on the next load", async () => {
    const a = schedule({ id: "a" });
    routeFetch({
      [LIST]: [json(503, { code: "sandbox_unavailable" }), items(a)],
    });
    const { result } = renderHook(() => useSchedules());
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.error).toBe("sandbox_unavailable");
    expect(result.current.schedules).toEqual([]);
    await act(() => result.current.reload());
    expect(result.current.error).toBeNull();
    expect(result.current.schedules).toEqual([a]);
  });

  it("drops a failed load's error once the stream brings a schedule", async () => {
    const a = schedule({ id: "a" });
    routeFetch({
      [LIST]: json(503, { code: "sandbox_unavailable" }),
      "GET /api/sessions": json(200, { items: [] }),
      "GET /api/projects": json(200, { items: [] }),
    });
    const { result } = renderBoth();
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.error).toBe("sandbox_unavailable");
    // Another kind of frame says nothing of the schedules.
    act(() =>
      stream().emit("app", { kind: "session.removed", sessionId: "x" }),
    );
    expect(result.current.error).toBe("sandbox_unavailable");
    act(() => stream().emit("app", updated(a)));
    expect(result.current.error).toBeNull();
    expect(result.current.schedules).toEqual([a]);
  });
});
