import { FakeEventSource } from "../test/fakeEventSource";
import type { TypedEvent } from "../contract/events.gen";
import type { AppEvent } from "./types.gen";
import {
  onStreamGaveUp,
  streamAppEvents,
  streamChatEvents,
  streamSessionEvents,
} from ".";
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
    closeSession();
    closeApp();
  });
});

describe("streamAppEvents", () => {
  beforeEach(() => {
    FakeEventSource.reset();
  });

  it("passes app frames through and reports every open", () => {
    const got: AppEvent[] = [];
    const onOpen = vi.fn();
    streamAppEvents({
      EventSource: FakeEventSource,
      onEvent: (e) => got.push(e),
      onOpen,
    });
    const es = FakeEventSource.last();
    expect(es.url).toBe("/api/events");
    es.open();
    es.emit("app", { kind: "session.removed", sessionId: "a" });
    es.emit("app", "null");
    expect(got).toHaveLength(1);
    expect(onOpen).toHaveBeenCalledTimes(1);
  });
});

describe("streamChatEvents", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    forgetBackoffs();
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("reads a chat's log on the session stream's wire format, resuming after its last seq", () => {
    const got: number[] = [];
    streamChatEvents("c1", {
      EventSource: FakeEventSource,
      backoffMs: 100,
      onEvent: (e) => got.push(e.seq ?? -1),
    });
    const first = FakeEventSource.last();
    expect(first.url).toBe("/api/chats/c1/events");
    first.open();
    first.emit("flow", status(1));
    first.emit("flow", status(2));
    first.fail(true);
    vi.advanceTimersByTime(100);
    const second = FakeEventSource.last();
    expect(second.url).toBe("/api/chats/c1/events?after=2");
    second.emit("flow", status(3));
    expect(got).toEqual([1, 2, 3]);
  });
});
