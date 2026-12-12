import { fixtureEvents, mk } from "../test/flowEvents";
import type { TypedEvent } from "../contract/events.gen";
import { foldEvents } from "./fold";
import {
  emptyStream,
  reduceStream,
  restoreStream,
  type StreamState,
} from "./state";

function feed(events: Parameters<typeof mk>[]): StreamState {
  return events.reduce<StreamState>(
    (s, args) => reduceStream(s, { type: "event", event: mk(...args) }),
    emptyStream,
  );
}

describe("reduceStream", () => {
  it("keeps durable events in seq order and drops replays", () => {
    let s = emptyStream;
    for (const e of fixtureEvents("demo.jsonl")) {
      s = reduceStream(s, { type: "event", event: e });
    }
    const replay = reduceStream(s, {
      type: "event",
      event: fixtureEvents("demo.jsonl")[3],
    });
    expect(replay).toBe(s);
    expect(s.lastSeq).toBe(28);
    expect(s.events.map((e) => e.seq)).toEqual(
      Array.from({ length: 28 }, (_, i) => i + 1),
    );
  });

  it("appends deltas to an open block until the durable text replaces it", () => {
    let s = feed([
      ["assistant.text_delta", { blockId: "b1", text: "Hel" }],
      ["assistant.text_delta", { blockId: "b2", text: "Other" }],
      ["assistant.text_delta", { blockId: "b1", text: "lo" }],
    ]);
    expect(s.live).toEqual([
      { blockId: "b1", text: "Hello" },
      { blockId: "b2", text: "Other" },
    ]);
    s = reduceStream(s, {
      type: "event",
      event: mk(
        "assistant.text",
        { blockId: "b1", text: "Hello." },
        { seq: 1 },
      ),
    });
    expect(s.live).toEqual([{ blockId: "b2", text: "Other" }]);
    // A late delta of a finished block is stale.
    const late = reduceStream(s, {
      type: "event",
      event: mk("assistant.text_delta", { blockId: "b1", text: "!" }),
    });
    expect(late).toBe(s);
  });
  it("drops half-streamed blocks when their turn ends without their text", () => {
    let s = feed([
      [
        "turn.started",
        { messageId: "m1", provider: "claude", model: "x" },
        { seq: 1, turn: "t1" },
      ],
      [
        "assistant.text_delta",
        { blockId: "b1", text: "Half a para" },
        { turn: "t1" },
      ],
    ]);
    expect(s.live).toEqual([{ blockId: "b1", text: "Half a para" }]);
    s = reduceStream(s, {
      type: "event",
      event: mk(
        "turn.ended",
        { outcome: "lost", durationMs: 0 },
        { seq: 2, turn: "t1" },
      ),
    });
    expect(s.live).toEqual([]);
    // A late delta of the ended turn's block is stale.
    const late = reduceStream(s, {
      type: "event",
      event: mk("assistant.text_delta", { blockId: "b1", text: "graph" }),
    });
    expect(late).toBe(s);
  });
});

describe("reduceStream with a batch", () => {
  const mixed = (): TypedEvent[] => [
    mk(
      "turn.started",
      { messageId: "m1", provider: "claude", model: "x" },
      { seq: 1, turn: "t1" },
    ),
    mk("assistant.text_delta", { blockId: "b1", text: "Hel" }, { turn: "t1" }),
    mk("assistant.text_delta", { blockId: "b2", text: "Half" }, { turn: "t1" }),
    mk("assistant.text_delta", { blockId: "b1", text: "lo" }, { turn: "t1" }),
    mk(
      "assistant.text",
      { blockId: "b1", text: "Hello" },
      { seq: 2, turn: "t1" },
    ),
    // A replay of a seq already applied.
    mk(
      "assistant.text",
      { blockId: "b1", text: "Hello" },
      { seq: 2, turn: "t1" },
    ),
    mk("assistant.text_delta", { blockId: "b1", text: "!" }, { turn: "t1" }),
    mk("live.snapshot", {
      blocks: [
        { blockId: "b1", text: "Hello" },
        { blockId: "b2", text: "Half a" },
      ],
    }),
    mk("tool.progress", { toolId: "t", elapsedMs: 5 }),
    mk(
      "turn.ended",
      { outcome: "lost", durationMs: 0 },
      { seq: 3, turn: "t1" },
    ),
    mk("assistant.text_delta", { blockId: "b2", text: "late" }, { turn: "t1" }),
    mk("notice", { code: "c", level: "info" }),
    mk("stream.caught_up", { seq: 4 }),
    mk("notice", { code: "d", level: "info" }, { seq: 3 }),
  ];

  function oneByOne(s: StreamState, events: TypedEvent[]): StreamState {
    return events.reduce<StreamState>(
      (acc, event) => reduceStream(acc, { type: "event", event }),
      s,
    );
  }

  it("gives the state the same events give one by one", () => {
    const events = mixed();
    const batched = reduceStream(emptyStream, { type: "events", events });
    const single = oneByOne(emptyStream, events);
    expect(batched).toEqual(single);
    expect(batched.lastSeq).toBe(4);
    expect(batched.events.map((e) => e.seq)).toEqual([1, 2, 3, undefined]);
    expect(batched.live).toEqual([]);
    expect(batched.done).toEqual({ b1: true, b2: true });
    expect(batched.caughtUp).toBe(true);
    // Split anywhere, two batches give it too.
    for (let i = 0; i <= events.length; i++) {
      const a = reduceStream(emptyStream, {
        type: "events",
        events: events.slice(0, i),
      });
      expect(
        reduceStream(a, { type: "events", events: events.slice(i) }),
      ).toEqual(single);
    }
  });
});

describe("restoreStream", () => {
  const remembered = (): StreamState => {
    let s: StreamState = { ...emptyStream, replayTo: 28 };
    for (const e of fixtureEvents("demo.jsonl")) {
      s = reduceStream(s, { type: "event", event: e });
    }
    s = reduceStream(s, {
      type: "events",
      events: [
        mk("stream.caught_up", { seq: 28 }),
        mk("assistant.text_delta", { blockId: "b", text: "Hi" }),
      ],
    });
    return s;
  };

  it("shows at once and reads the gap to the summary's seq back", () => {
    const s = restoreStream(remembered(), 40);
    expect(s.live).toEqual([]);
    expect(s.caughtUp).toBeUndefined();
    expect(s.restored).toBe(true);
    expect(s.replayTo).toBe(40);
    const f = foldEvents(s);
    expect(f.ended).toBe(true);
    expect(f.readBack).toBe(false);
    expect(f.replay).toBe(true);
    // A reopen keeps it; the new stream's caught_up ends the read-back.
    const open = reduceStream(s, { type: "open" });
    expect(open.restored).toBe(true);
    const done = reduceStream(open, {
      type: "event",
      event: mk("stream.caught_up", { seq: 28 }),
    });
    expect(foldEvents(done).readBack).toBe(true);
    expect(foldEvents(done).replay).toBe(false);
  });
});
