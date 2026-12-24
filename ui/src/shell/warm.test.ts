import { act, renderHook } from "@testing-library/react";

import * as api from "../api";
import type { SessionSummary } from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { viewSession } from "../timeline/sessionStreams";
import { clearSessionStreamCache } from "../timeline/useSessionStream";
import { setTalksOf, talksOf } from "./talks";
import { cancelWarmView, forgetView, useWarmWaiting, warmView } from "./warm";

vi.mock("../api", { spy: true });

const s = (id: string, over: Partial<SessionSummary> = {}) =>
  ({
    id,
    projectId: "p1",
    status: "done",
    unseen: false,
    lastSeq: 3,
    ...over,
  }) as SessionSummary;

const streams = (id: string) =>
  FakeEventSource.forUrl(`/api/sessions/${id}/events`);
const warm = (session: SessionSummary, hovered = true) =>
  warmView(session, { EventSource: FakeEventSource, hovered });
const finish = (id: string, seq = 3) =>
  act(() => {
    const es = streams(id).slice(-1)[0];
    es.open();
    es.emit("flow", {
      v: 1,
      seq,
      ts: "2026-12-01T10:00:00Z",
      session: id,
      kind: "session.status",
      data: { status: "done" },
    });
    es.caughtUp(seq);
  });

const ids = ["a", "b", "c", "d", "e"];

beforeEach(() => {
  FakeEventSource.reset();
  clearSessionStreamCache();
  // What is read is told by the calls: no answer comes.
  const never = new Promise<never>(() => {});
  vi.mocked(api.getSession).mockReturnValue(never);
  vi.mocked(api.listPreviews).mockReturnValue(never);
  vi.mocked(api.listDeployTargets).mockReturnValue(never);
  vi.mocked(api.getSessionUsage).mockReturnValue(never);
});
afterEach(() => {
  ids.forEach(forgetView);
  vi.useRealTimers();
  vi.clearAllMocks();
});

describe("warmView", () => {
  it("reads a standard session's log, worktrees and previews", () => {
    warm(s("a"));
    expect(streams("a")).toHaveLength(1);
    expect(api.getSession).toHaveBeenCalledWith("a");
    expect(api.listPreviews).toHaveBeenCalledWith("a");
    expect(api.listDeployTargets).not.toHaveBeenCalled();
    expect(api.getSessionUsage).not.toHaveBeenCalled();
  });

  it("reads an orchestrator's usage, a release's deploy targets, the worktrees it works in", () => {
    warm(
      s("a", {
        role: "orchestrator",
        worksIn: "b",
        course: {
          steps: [],
          release: {},
        } as unknown as SessionSummary["course"],
      }),
    );
    expect(api.getSession).toHaveBeenCalledWith("b");
    expect(api.listDeployTargets).toHaveBeenCalledWith("p1");
    expect(api.getSessionUsage).toHaveBeenCalledWith("a", { turns: true });
  });

  it("reads of a child what its view shows only", () => {
    warm(s("a", { parentId: "b" }));
    expect(streams("a")).toHaveLength(1);
    expect(api.getSession).toHaveBeenCalledWith("a");
    expect(api.listPreviews).not.toHaveBeenCalled();
  });

  it("reads once per lastSeq", () => {
    warm(s("a"));
    finish("a");
    warm(s("a"));
    expect(streams("a")).toHaveLength(1);
    warm(s("a", { lastSeq: 4 }));
    expect(streams("a")).toHaveLength(2);
  });

  it("reads again after a cancel only what was cut short", () => {
    warm(s("a"));
    cancelWarmView("a");
    expect(streams("a")[0].closed).toBe(true);
    warm(s("a"));
    expect(streams("a")).toHaveLength(2);
    finish("a");
    cancelWarmView("a");
    warm(s("a"));
    expect(streams("a")).toHaveLength(2);
  });

  it("ends on leaving a row only the read the hover began", () => {
    // Read in the background first, then rested on: at the same seq, and once
    // its summary moved on.
    warm(s("a"), false);
    for (const lastSeq of [3, 4]) {
      warm(s("a", { lastSeq }));
      cancelWarmView("a");
      expect(streams("a")[0].closed).toBe(false);
    }
    // Rested on first, then wanted in the background.
    warm(s("b"));
    warm(s("b"), false);
    cancelWarmView("b");
    expect(streams("b")[0].closed).toBe(false);
    // The background's done, the next one is the hover's again.
    finish("a", 4);
    warm(s("a", { lastSeq: 5 }));
    expect(streams("a")).toHaveLength(2);
    cancelWarmView("a");
    expect(streams("a")[1].closed).toBe(true);
  });

  it("holds nothing of a forgotten session", () => {
    warm(s("a"));
    finish("a");
    expect(viewSession("a").snapshot().lastSeq).toBe(3);
    setTalksOf("a", true);
    forgetView("a");
    expect(viewSession("a").snapshot().lastSeq).toBe(0);
    expect(talksOf("a")).toBe(false);
    warm(s("a"));
    expect(streams("a")).toHaveLength(2);
  });
});

describe("useWarmWaiting", () => {
  const needs = (id: string) => s(id, { status: "question" });
  const list = [s("e"), ...["a", "b", "c", "d"].map(needs)];
  const opened = () => ids.filter((id) => streams(id).length > 0);
  const wait = (ms: number) => act(() => vi.advanceTimersByTime(ms));
  const run = (enabled: boolean, shownId?: string) =>
    renderHook(
      (p: { enabled: boolean }) =>
        useWarmWaiting(list, {
          ...p,
          shownId,
          EventSource: FakeEventSource,
        }),
      { initialProps: { enabled } },
    );

  beforeEach(() => vi.useFakeTimers());

  it("reads the first three that wait, one after the other", () => {
    run(true);
    expect(opened()).toEqual(["a"]);
    wait(1000);
    expect(opened()).toEqual(["a"]);
    finish("a");
    wait(100);
    expect(opened()).toEqual(["a", "b"]);
    // One that does not end holds the next up for so long only.
    wait(3000);
    expect(opened()).toEqual(["a", "b", "c"]);
    finish("c");
    wait(10_000);
    expect(opened()).toEqual(["a", "b", "c"]);
  });

  it("leaves out the one on screen, and reads only once enabled", () => {
    const { rerender, unmount } = run(false, "a");
    wait(10_000);
    expect(opened()).toEqual([]);
    rerender({ enabled: true });
    expect(opened()).toEqual(["b"]);
    unmount();
    wait(10_000);
    expect(opened()).toEqual(["b"]);
  });
});
