import { act, renderHook } from "@testing-library/react";
import { StrictMode } from "react";

import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { cancelWarm, forgetSession, warmSession } from "./sessionStreams";
import type { StreamState } from "./state";
import { clearSessionStreamCache, useSessionStream } from "./useSessionStream";

const url = (id: string) => `/api/sessions/${id}/events`;
const status = (seq: number, value: "working" | "idle" = "working") =>
  mk("session.status", { status: value }, { seq });
const delta = (text: string) =>
  mk("assistant.text_delta", { blockId: "b", text });

function warm(id = "s1", sinceSeq?: number): FakeEventSource {
  warmSession(id, { sinceSeq, EventSource: FakeEventSource });
  return FakeEventSource.last();
}

// view mounts the hook and records the state of every render.
function view(
  id = "s1",
  opts: { sinceSeq?: number; onStatus?: (s: string) => void } = {},
  strict = false,
) {
  const renders: StreamState[] = [];
  const hook = renderHook(
    () => {
      const state = useSessionStream(id, {
        EventSource: FakeEventSource,
        ...opts,
      });
      renders.push(state);
      return state;
    },
    strict ? { wrapper: StrictMode } : {},
  );
  return { ...hook, renders };
}

const feed = (es: FakeEventSource, ...seqs: number[]) =>
  act(() => {
    for (const seq of seqs) es.emit("flow", status(seq));
  });

const seqs = (s: StreamState) => s.events.map((e) => e.seq);

const openCount = () =>
  FakeEventSource.instances.filter((es) => !es.closed).length;

// readWhole warms a session to its log's end.
function readWhole(id: string, upTo: number): void {
  const es = warm(id);
  es.open();
  for (let seq = 1; seq <= upTo; seq++) es.emit("flow", status(seq));
  es.caughtUp(upTo);
}

describe("session streams", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    clearSessionStreamCache();
    FakeEventSource.reset();
  });
  afterEach(() => vi.useRealTimers());

  it("reads a log back with no view, for the next view's first render", () => {
    const es = warm("s1", 3);
    expect(es.url).toBe(url("s1"));
    es.open();
    for (const seq of [1, 2, 3]) es.emit("flow", status(seq));
    expect(es.closed).toBe(false);
    es.caughtUp(3);
    expect(es.closed).toBe(true);
    expect(vi.getTimerCount()).toBe(0);

    const { renders } = view("s1", { sinceSeq: 3 });
    expect(seqs(renders[0])).toEqual([1, 2, 3]);
    expect(renders[0].restored).toBe(true);
    // One state from the first render on, and the stream reads on after it.
    expect(new Set(renders).size).toBe(1);
    expect(FakeEventSource.instances).toHaveLength(2);
    expect(FakeEventSource.last().url).toBe(`${url("s1")}?after=3`);
  });

  it("hands its connection to a view that mounts meanwhile", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    const { result, renders } = view("s1", { sinceSeq: 3 });
    expect(FakeEventSource.instances).toHaveLength(1);
    expect(result.current.replayTo).toBe(3);
    expect(result.current.restored).toBeUndefined();
    feed(es, 2, 3);
    expect(result.current.events).toHaveLength(0);
    act(() => es.caughtUp(3));
    expect(seqs(result.current)).toEqual([1, 2, 3]);
    expect(result.current.caughtUp).toBe(true);
    // Nothing of the read-back showed on the way.
    expect(new Set(renders.map((s) => s.events.length))).toEqual(
      new Set([0, 3]),
    );
    // It is the view's now: it stays open, live frames come in batches.
    expect(es.closed).toBe(false);
    feed(es, 4);
    expect(result.current.lastSeq).toBe(3);
    act(() => vi.advanceTimersByTime(16));
    expect(result.current.lastSeq).toBe(4);
  });

  it("does not end a hold the view took over on the warm read's own limit", () => {
    const es = warm();
    es.open();
    const { result } = view();
    act(() => vi.advanceTimersByTime(5000));
    feed(es, 1);
    // Still a read-back: a batch's window applies nothing.
    act(() => vi.advanceTimersByTime(16));
    expect(result.current.lastSeq).toBe(0);
    expect(result.current.reading).toBe(true);
    act(() => es.caughtUp(1));
    expect(result.current.lastSeq).toBe(1);
    expect(es.closed).toBe(false);
  });

  it("keeps what a cancelled warm read held as a head start", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    es.emit("flow", delta("Hi"));
    es.emit("flow", status(2));
    cancelWarm("s1");
    expect(es.closed).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    const { result } = view("s1", { sinceSeq: 4 });
    expect(FakeEventSource.last().url).toBe(`${url("s1")}?after=2`);
    expect(seqs(result.current)).toEqual([1, 2]);
    expect(result.current.live).toEqual([]);
    // Not a transcript to show yet.
    expect(result.current.restored).toBeUndefined();
    expect(result.current.reading).toBeUndefined();
    expect(result.current.replayTo).toBe(4);
  });

  it("does not cancel a read a view took over", () => {
    const es = warm();
    view();
    cancelWarm("s1");
    expect(es.closed).toBe(false);
    cancelWarm("unknown");
  });

  it("warms nothing open or remembered whole, and reads on when behind", () => {
    const es = warm();
    warm();
    expect(FakeEventSource.instances).toHaveLength(1);
    es.open();
    es.emit("flow", status(1));
    es.caughtUp(1);
    warm();
    warm("s1", 1);
    expect(FakeEventSource.instances).toHaveLength(1);

    const more = warm("s1", 2);
    expect(FakeEventSource.instances).toHaveLength(2);
    expect(more.url).toBe(`${url("s1")}?after=1`);
    more.open();
    more.emit("flow", status(2));
    more.caughtUp(2);
    const { renders } = view("s1", { sinceSeq: 2 });
    expect(seqs(renders[0])).toEqual([1, 2]);
    expect(renders[0].restored).toBe(true);
    expect(FakeEventSource.instances).toHaveLength(3);
    // The view's own connection.
    warm("s1", 9);
    expect(FakeEventSource.instances).toHaveLength(3);
  });

  it("tells a view only the statuses applied while it is there", () => {
    readWhole("s1", 2);
    const onStatus = vi.fn();
    view("s1", { sinceSeq: 1, onStatus });
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.caughtUp(2);
    });
    expect(onStatus).not.toHaveBeenCalled();
    act(() => {
      es.emit("flow", status(3, "idle"));
      vi.advanceTimersByTime(16);
    });
    expect(onStatus.mock.calls).toEqual([["idle"]]);
  });

  it("tells a view that took a warm read over what it held past sinceSeq", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    es.emit("flow", status(2, "idle"));
    const onStatus = vi.fn();
    view("s1", { sinceSeq: 1, onStatus });
    expect(onStatus).not.toHaveBeenCalled();
    act(() => es.caughtUp(2));
    expect(onStatus.mock.calls).toEqual([["idle"]]);
  });

  it("leaves nothing of a session forgotten while it warms", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    forgetSession("s1");
    expect(es.closed).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    es.emit("flow", status(2));
    es.caughtUp(2);
    const { renders } = view();
    expect(renders[0].events).toHaveLength(0);
    expect(FakeEventSource.last().url).toBe(url("s1"));
  });

  it("keeps a forgotten session's view going, not its state", () => {
    const first = view();
    const es = FakeEventSource.last();
    act(() => es.open());
    forgetSession("s1");
    feed(es, 1);
    act(() => es.caughtUp(1));
    expect(first.result.current.lastSeq).toBe(1);
    first.unmount();
    expect(es.closed).toBe(true);
    expect(view().renders[0].events).toHaveLength(0);
    expect(FakeEventSource.last().url).toBe(url("s1"));
  });

  it("remembers 16 sessions, the least recently used goes first", () => {
    // Open the whole time: never evicted, nor counted.
    const busy = view("busy");
    const busyStream = FakeEventSource.last();
    for (let i = 0; i < 16; i++) readWhole(`r${i}`, 1);
    // A use: r1 is the oldest now.
    warmSession("r0", { EventSource: FakeEventSource });
    readWhole("r16", 1);

    const read = (id: string) => {
      const v = view(id);
      const { length } = v.renders[0].events;
      v.unmount();
      return length;
    };
    expect(read("r0")).toBe(1);
    expect(read("r2")).toBe(1);
    expect(read("r16")).toBe(1);
    expect(read("r1")).toBe(0);
    feed(busyStream, 1);
    act(() => busyStream.caughtUp(1));
    expect(busy.result.current.lastSeq).toBe(1);
  });

  it("ends a warm read of a stream without the marker on a pause", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    vi.advanceTimersByTime(599);
    es.emit("flow", status(2));
    vi.advanceTimersByTime(599);
    expect(es.closed).toBe(false);
    // Live text does not put the end off.
    es.emit("flow", delta("Hi"));
    vi.advanceTimersByTime(1);
    expect(es.closed).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    const { renders } = view();
    expect(seqs(renders[0])).toEqual([1, 2]);
    expect(renders[0].restored).toBeUndefined();
    expect(FakeEventSource.last().url).toBe(`${url("s1")}?after=2`);
  });

  it("ends a warm read no frame comes for", () => {
    const es = warm();
    es.fail(false);
    vi.advanceTimersByTime(4999);
    expect(es.closed).toBe(false);
    vi.advanceTimersByTime(1);
    expect(es.closed).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("goes on with what it held when a warm read reconnects", () => {
    const es = warm();
    es.open();
    es.emit("flow", status(1));
    es.fail(false);
    es.open();
    es.emit("flow", status(1));
    es.emit("flow", status(2));
    es.caughtUp(2);
    expect(seqs(view().renders[0])).toEqual([1, 2]);
  });

  it("reads the log anew when it ends before what the view has", () => {
    readWhole("s1", 5);
    const { result } = view("s1", { sinceSeq: 5 });
    const es = FakeEventSource.last();
    expect(es.url).toBe(`${url("s1")}?after=5`);
    // A crash lost seqs 4 and 5, the log goes on with another 4.
    act(() => {
      es.open();
      es.caughtUp(4);
    });
    const again = FakeEventSource.last();
    expect(es.closed).toBe(true);
    expect(again.url).toBe(url("s1"));
    act(() => again.open());
    feed(again, 1, 2, 3);
    act(() => {
      again.emit(
        "flow",
        mk("turn.ended", { outcome: "lost", durationMs: 1 }, { seq: 4 }),
      );
      again.caughtUp(4);
    });
    expect(seqs(result.current)).toEqual([1, 2, 3, 4]);
    expect(result.current.events[3].kind).toBe("turn.ended");
    expect(result.current.caughtUp).toBe(true);
    // All of it is the past, none of it news.
    expect(result.current.replayTo).toBe(4);
    expect(openCount()).toBe(1);
  });

  it("drops the live text a read-back held when it reconnects", () => {
    const { result } = view();
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.emit("flow", status(1));
      es.emit("flow", delta("Hal"));
      es.fail(false);
      es.open();
      es.emit("flow", status(2));
      es.caughtUp(2);
    });
    expect(seqs(result.current)).toEqual([1, 2]);
    expect(result.current.live).toEqual([]);
  });

  it("shows the gap whole and the open text again after a reconnect", () => {
    const { result, renders } = view();
    const es = FakeEventSource.last();
    act(() => {
      es.open();
      es.emit("flow", status(1));
      es.caughtUp(1);
    });
    act(() => {
      es.emit("flow", delta("Hel"));
      vi.advanceTimersByTime(16);
    });
    act(() => {
      es.fail(false);
      es.open();
    });
    // The gap comes from the log, past a live batch's window.
    act(() => {
      es.emit("flow", status(2));
      vi.advanceTimersByTime(100);
    });
    act(() => {
      es.emit("flow", status(3));
      es.caughtUp(3);
    });
    expect(new Set(renders.map((s) => s.lastSeq))).toEqual(new Set([0, 1, 3]));
    act(() => {
      es.emit(
        "flow",
        mk("live.snapshot", { blocks: [{ blockId: "b", text: "Hello wo" }] }),
      );
      es.emit("flow", delta("rld"));
      vi.advanceTimersByTime(16);
    });
    expect(result.current.live).toEqual([
      { blockId: "b", text: "Hello world" },
    ]);
  });

  it("holds a view's read-back 5 s at most, however long the log", () => {
    const { result } = view();
    const es = FakeEventSource.last();
    act(() => es.open());
    for (let seq = 1; seq <= 50; seq++) {
      // Too close together to end the hold on a pause.
      feed(es, seq);
      act(() => vi.advanceTimersByTime(100));
    }
    expect(result.current.lastSeq).toBe(50);
  });

  it("is one connection under StrictMode, with every event once", () => {
    const onStatus = vi.fn();
    const es0 = warm();
    es0.open();
    es0.emit("flow", status(1));
    const { result } = view("s1", { onStatus }, true);
    expect(openCount()).toBe(1);
    const es = FakeEventSource.last();
    expect(es.url).toBe(`${url("s1")}?after=1`);
    act(() => es.open());
    feed(es, 2);
    act(() => es.caughtUp(2));
    expect(seqs(result.current)).toEqual([1, 2]);
    expect(onStatus).toHaveBeenCalledTimes(2);
  });

  it("shares one connection between two views of a session", () => {
    const a = view();
    const es = FakeEventSource.last();
    const b = view();
    expect(FakeEventSource.instances).toHaveLength(1);
    act(() => es.open());
    a.unmount();
    expect(es.closed).toBe(false);
    feed(es, 1);
    act(() => es.caughtUp(1));
    expect(b.result.current.lastSeq).toBe(1);
    b.unmount();
    expect(es.closed).toBe(true);
  });
});
