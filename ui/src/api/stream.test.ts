import { FakeEventSource } from "../test/fakeEventSource";
import type { TypedEvent } from "../contract/events.gen";
import { onStreamGaveUp, streamAppEvents, streamSessionEvents } from ".";
import { forgetBackoffs } from "./stream";

function ev(seq: number | undefined, kind: string, data: unknown) {
  return {
    v: 1,
    ...(seq === undefined ? {} : { seq }),
    ts: "2026-11-26T12:00:00Z",
    session: "s1",
    kind,
    data,
  };
}

const status = (seq: number) =>
  ev(seq, "session.status", { status: "working" });

describe("streamSessionEvents", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    // A stream a test left backing off would be nudged by the next one's open.
    forgetBackoffs();
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("delivers flow frames once, in seq order, ephemeral ones always", () => {
    const got: TypedEvent[] = [];
    streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      onEvent: (e) => got.push(e),
    });
    const es = FakeEventSource.last();
    expect(es.url).toBe("/api/sessions/s1/events");
    es.open();
    es.emit("flow", status(1));
    es.emit("flow", status(2));
    es.emit("flow", status(1));
    es.emit(
      "flow",
      ev(undefined, "assistant.text_delta", { blockId: "b", text: "x" }),
    );
    es.emit("flow", status(3));
    // Not JSON, an unknown kind: skipped.
    es.emit("flow", "{not json");
    es.emit("flow", ev(9, "future.kind", {}));
    expect(got.map((e) => e.seq ?? e.kind)).toEqual([
      1,
      2,
      "assistant.text_delta",
      3,
    ]);
  });

  it("recreates a closed stream after the last seq, with a backoff", () => {
    const got: number[] = [];
    streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 100,
      onEvent: (e) => got.push(e.seq ?? -1),
    });
    const first = FakeEventSource.last();
    first.open();
    first.emit("flow", status(1));
    first.emit("flow", status(2));
    first.fail(true);
    vi.advanceTimersByTime(99);
    expect(FakeEventSource.instances).toHaveLength(1);
    vi.advanceTimersByTime(1);
    const second = FakeEventSource.last();
    expect(second.url).toBe("/api/sessions/s1/events?after=2");
    // Late frames of the old source are ignored.
    first.emit("flow", status(7));
    second.emit("flow", status(3));
    expect(got).toEqual([1, 2, 3]);
  });

  it("doubles the backoff from failure to failure, an open starts it over", () => {
    streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 100,
      onEvent: () => {},
    });
    const count = () => FakeEventSource.instances.length;
    FakeEventSource.last().fail(true);
    vi.advanceTimersByTime(100);
    expect(count()).toBe(2);
    FakeEventSource.last().fail(true);
    vi.advanceTimersByTime(199);
    expect(count()).toBe(2);
    vi.advanceTimersByTime(1);
    expect(count()).toBe(3);
    FakeEventSource.last().open();
    FakeEventSource.last().fail(true);
    vi.advanceTimersByTime(100);
    expect(count()).toBe(4);
  });

  it("tells listeners when the browser gives up, not while it retries", () => {
    const gaveUp = vi.fn();
    const off = onStreamGaveUp(gaveUp);
    const close = streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      onEvent: () => {},
    });
    FakeEventSource.last().fail(false);
    expect(gaveUp).not.toHaveBeenCalled();
    FakeEventSource.last().fail(true);
    expect(gaveUp).toHaveBeenCalledTimes(1);
    off();
    close();
  });

  it("closes for good: no events, no reconnect", () => {
    const onEvent = vi.fn();
    const close = streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 10,
      onEvent,
    });
    const es = FakeEventSource.last();
    es.fail(true);
    close();
    vi.advanceTimersByTime(1000);
    expect(FakeEventSource.instances).toHaveLength(1);
    es.emit("flow", status(1));
    expect(onEvent).not.toHaveBeenCalled();
  });

  it("redials at once when another stream opens, not after its backoff", () => {
    const closeSession = streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 1000,
      onEvent: () => {},
    });
    const closeApp = streamAppEvents({
      EventSource: FakeEventSource,
      onEvent: () => {},
    });
    const [session, app] = FakeEventSource.instances;
    session.fail(true);
    app.open();
    expect(FakeEventSource.instances).toHaveLength(3);
    expect(FakeEventSource.last().url).toBe("/api/sessions/s1/events");
    // Once per outage: one that fails again on its own waits its backoff out.
    FakeEventSource.last().fail(true);
    app.open();
    expect(FakeEventSource.instances).toHaveLength(3);
    vi.advanceTimersByTime(2000);
    expect(FakeEventSource.instances).toHaveLength(4);
    closeSession();
    closeApp();
  });
});
