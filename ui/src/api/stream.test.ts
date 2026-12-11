import { FakeEventSource } from "../test/fakeEventSource";
import type { TypedEvent } from "../contract/events.gen";
import type { AppEvent } from "./types.gen";
import { onStreamGaveUp, streamAppEvents, streamSessionEvents } from ".";
import { backoffsPending, forgetBackoffs } from "./stream";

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
    es.emit("flow", status(2));
    es.emit("flow", status(1));
    es.emit(
      "flow",
      ev(undefined, "assistant.text_delta", { blockId: "b", text: "x" }),
    );
    es.emit(
      "flow",
      ev(undefined, "assistant.text_delta", { blockId: "b", text: "y" }),
    );
    es.emit("flow", status(3));
    // Not a flow frame, not JSON, an unknown kind: all skipped.
    es.emit("message", status(4));
    es.emit("flow", "{not json");
    es.emit("flow", ev(9, "future.kind", {}));
    expect(got.map((e) => e.seq ?? e.kind)).toEqual([
      1,
      2,
      "assistant.text_delta",
      "assistant.text_delta",
      3,
    ]);
  });

  it("leaves reconnects to the browser while it retries", () => {
    streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      onEvent: () => {},
    });
    FakeEventSource.last().fail(false);
    vi.advanceTimersByTime(60000);
    expect(FakeEventSource.instances).toHaveLength(1);
  });

  it("recreates a closed stream after the last seq, with a growing backoff", () => {
    const got: number[] = [];
    const onOpen = vi.fn();
    streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 100,
      maxBackoffMs: 250,
      onEvent: (e) => got.push(e.seq ?? -1),
      onOpen,
    });
    const first = FakeEventSource.last();
    first.open();
    first.emit("flow", status(1));
    first.emit("flow", status(2));
    first.fail(true);
    expect(first.closed).toBe(true);
    vi.advanceTimersByTime(99);
    expect(FakeEventSource.instances).toHaveLength(1);
    vi.advanceTimersByTime(1);
    const second = FakeEventSource.last();
    expect(second.url).toBe("/api/sessions/s1/events?after=2");
    // Late frames of the old source are ignored.
    first.emit("flow", status(7));
    second.emit("flow", status(2));
    second.emit("flow", status(3));
    expect(got).toEqual([1, 2, 3]);

    second.fail(true);
    vi.advanceTimersByTime(199);
    expect(FakeEventSource.instances).toHaveLength(2);
    vi.advanceTimersByTime(1);
    const third = FakeEventSource.last();
    expect(third.url).toBe("/api/sessions/s1/events?after=3");
    third.fail(true);
    vi.advanceTimersByTime(249);
    expect(FakeEventSource.instances).toHaveLength(3);
    vi.advanceTimersByTime(1);
    // An open resets the backoff.
    const fourth = FakeEventSource.last();
    fourth.open();
    expect(onOpen).toHaveBeenCalledTimes(2);
    fourth.fail(true);
    vi.advanceTimersByTime(100);
    expect(FakeEventSource.instances).toHaveLength(5);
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
    vi.advanceTimersByTime(1000);
    FakeEventSource.last().fail(true);
    expect(gaveUp).toHaveBeenCalledTimes(1);
    close();
  });

  it("starts after a given seq", () => {
    const got: number[] = [];
    streamSessionEvents("s 1", {
      EventSource: FakeEventSource,
      after: 5,
      onEvent: (e) => got.push(e.seq ?? -1),
    });
    const es = FakeEventSource.last();
    expect(es.url).toBe("/api/sessions/s%201/events?after=5");
    es.emit("flow", status(5));
    es.emit("flow", status(6));
    expect(got).toEqual([6]);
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

    const close2 = streamSessionEvents("s2", {
      EventSource: FakeEventSource,
      onEvent,
    });
    const es2 = FakeEventSource.last();
    close2();
    expect(es2.closed).toBe(true);
    es2.open();
    es2.fail(true);
    vi.advanceTimersByTime(60000);
    expect(FakeEventSource.instances).toHaveLength(2);
  });

  it("redials at once when another stream opens, not after its backoff", () => {
    const closeSession = streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      backoffMs: 1000,
      onEvent: () => {},
    });
    const session = FakeEventSource.last();
    session.open();
    session.emit("flow", status(4));
    const closeApp = streamAppEvents({
      EventSource: FakeEventSource,
      backoffMs: 1000,
      onEvent: () => {},
    });
    const app = FakeEventSource.last();
    // The server goes away: the session stream's redial fails too, its wait
    // doubles; the app stream's redial reaches the server once it is back.
    session.fail(true);
    app.fail(true);
    vi.advanceTimersByTime(1000);
    const [, , sessionAgain, appAgain] = FakeEventSource.instances;
    expect(sessionAgain.url).toBe("/api/sessions/s1/events?after=4");
    expect(appAgain.url).toBe("/api/events");
    sessionAgain.fail(true);
    appAgain.open();
    expect(FakeEventSource.instances).toHaveLength(5);
    expect(FakeEventSource.last().url).toBe("/api/sessions/s1/events?after=4");
    // Its pending backoff is gone: no second redial later.
    vi.advanceTimersByTime(60000);
    expect(FakeEventSource.instances).toHaveLength(5);
    closeSession();
    closeApp();
  });

  it("redials a stream failing on its own once per outage, then keeps its backoff", () => {
    const closeSession = streamSessionEvents("gone", {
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
    // The app stream's open nudges the failed one once.
    expect(FakeEventSource.instances).toHaveLength(3);
    FakeEventSource.last().fail(true);
    expect(backoffsPending()).toBe(0);
    // A later reopen of the app stream (a proxy's idle cut) leaves it be.
    app.fail(false);
    app.open();
    expect(FakeEventSource.instances).toHaveLength(3);
    // Its own wait has doubled, the nudge did not reset it.
    vi.advanceTimersByTime(1999);
    expect(FakeEventSource.instances).toHaveLength(3);
    vi.advanceTimersByTime(1);
    expect(FakeEventSource.instances).toHaveLength(4);
    closeSession();
    closeApp();
  });

  it("backs off again when a redial cannot create its EventSource", () => {
    let refuse = false;
    class Refusing extends FakeEventSource {
      constructor(url: string) {
        if (refuse) throw new Error("refused");
        super(url);
      }
    }
    const onOpen = vi.fn();
    const closeSession = streamSessionEvents("s1", {
      EventSource: Refusing,
      backoffMs: 100,
      onEvent: () => {},
    });
    const closeApp = streamAppEvents({
      EventSource: FakeEventSource,
      onEvent: () => {},
      onOpen,
    });
    const [session, app] = FakeEventSource.instances;
    session.fail(true);
    refuse = true;
    app.open();
    expect(onOpen).toHaveBeenCalledTimes(1);
    refuse = false;
    vi.advanceTimersByTime(200);
    expect(FakeEventSource.last().url).toBe("/api/sessions/s1/events");
    expect(FakeEventSource.instances).toHaveLength(3);
    closeSession();
    closeApp();
  });

  it("forgets a closed stream's backoff", () => {
    const close = streamSessionEvents("s1", {
      EventSource: FakeEventSource,
      onEvent: () => {},
    });
    FakeEventSource.last().fail(true);
    expect(backoffsPending()).toBe(1);
    close();
    expect(backoffsPending()).toBe(0);
  });

  it("does nothing without an EventSource", () => {
    const close = streamSessionEvents("s1", { onEvent: () => {} });
    expect(() => close()).not.toThrow();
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
    es.emit("app", { kind: "session.removed", sessionId: "a" });
    es.emit("app", "null");
    es.emit("app", "[]");
    expect(got).toHaveLength(2);
    expect(onOpen).toHaveBeenCalledTimes(1);
  });
});
