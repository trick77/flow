import { fixtureEvents, mk } from "../test/flowEvents";
import type { TypedEvent } from "../contract/events.gen";
import { foldEvents } from "./fold";
import {
  emptyStream,
  reduceStream,
  restoreStream,
  sameLine,
  type StreamState,
} from "./state";

function feed(events: Parameters<typeof mk>[]): StreamState {
  return events.reduce<StreamState>(
    (s, args) => reduceStream(s, { type: "event", event: mk(...args) }),
    emptyStream,
  );
}

describe("reduceStream", () => {
  it("marks held frames until events are applied, whatever they are", () => {
    const held = reduceStream(emptyStream, { type: "reading" });
    expect(held.reading).toBe(true);
    expect(foldEvents(held).reading).toBe(true);
    expect(reduceStream(held, { type: "reading" })).toBe(held);
    // A reopen alone applies nothing.
    expect(reduceStream(held, { type: "open" }).reading).toBe(true);
    // Durable or not, even a replay that changes nothing else.
    const durable = reduceStream(held, {
      type: "events",
      events: fixtureEvents("demo.jsonl").slice(0, 3),
    });
    expect(durable.reading).toBeUndefined();
    expect(durable.lastSeq).toBe(3);
    expect(foldEvents(durable).reading).toBe(false);
    const again = reduceStream(
      { ...durable, reading: true },
      { type: "events", events: fixtureEvents("demo.jsonl").slice(0, 3) },
    );
    expect(again.reading).toBeUndefined();
    expect(again.events).toBe(durable.events);
    const marker = reduceStream(held, {
      type: "event",
      event: mk("stream.caught_up", { seq: 0 }),
    });
    expect(marker.reading).toBeUndefined();
    expect(marker.caughtUp).toBe(true);
  });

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

  it("streams no subagent's text: it shows under its subagent once written", () => {
    const s = feed([
      [
        "assistant.text_delta",
        { blockId: "s1", text: "Looking" },
        { parentTool: "ag" },
      ],
      ["assistant.text_delta", { blockId: "b1", text: "Hi" }],
    ]);
    expect(s.live).toEqual([{ blockId: "b1", text: "Hi" }]);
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

  it("takes a snapshot's blocks as the whole set, without finished ones", () => {
    let s = feed([
      ["assistant.text", { blockId: "done", text: "x" }, { seq: 1 }],
      ["assistant.text_delta", { blockId: "old", text: "gone" }],
    ]);
    s = reduceStream(s, {
      type: "event",
      event: mk("live.snapshot", {
        blocks: [
          { blockId: "done", text: "x" },
          { blockId: "b3", text: "So far" },
        ],
      }),
    });
    expect(s.live).toEqual([{ blockId: "b3", text: "So far" }]);
  });

  it("clears open blocks on open and ignores tool progress", () => {
    const s = feed([["assistant.text_delta", { blockId: "b", text: "x" }]]);
    const opened = reduceStream(s, { type: "open" });
    expect(opened.live).toEqual([]);
    expect(reduceStream(opened, { type: "open" })).toBe(opened);
    const progress = reduceStream(opened, {
      type: "event",
      event: mk("tool.progress", { toolId: "t", elapsedMs: 5 }),
    });
    expect(progress).toBe(opened);
  });

  it("marks the read-back over on stream.caught_up and keeps it across reconnects", () => {
    const s = feed([["notice", { code: "c", level: "info" }, { seq: 1 }]]);
    expect(s.caughtUp).toBeUndefined();
    const caught = reduceStream(s, {
      type: "event",
      event: mk("stream.caught_up", { seq: 1 }),
    });
    expect(caught.caughtUp).toBe(true);
    expect(caught.events).toBe(s.events);
    expect(
      reduceStream(caught, {
        type: "event",
        event: mk("stream.caught_up", { seq: 1 }),
      }),
    ).toBe(caught);
    const reopened = reduceStream(
      { ...caught, live: [{ blockId: "b", text: "x" }] },
      { type: "open" },
    );
    expect(reopened.caughtUp).toBe(true);
    expect(reopened.lastSeq).toBe(1);
  });

  it("numbers a durable event without seq after the last one", () => {
    const s = feed([["notice", { code: "c", level: "info" }]]);
    expect(s.lastSeq).toBe(1);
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

  it("returns the state itself for a batch that changes nothing", () => {
    const s = oneByOne(emptyStream, mixed());
    const replay = reduceStream(s, {
      type: "events",
      events: [
        mixed()[0],
        mixed()[4],
        mk("tool.progress", { toolId: "t", elapsedMs: 1 }),
      ],
    });
    expect(replay).toBe(s);
    expect(reduceStream(s, { type: "events", events: [] })).toBe(s);
  });

  it("keeps the line of appends, so the fold extends its folder", () => {
    const demo = fixtureEvents("demo.jsonl");
    const a = reduceStream(emptyStream, {
      type: "events",
      events: demo.slice(0, 20),
    });
    const fa = foldEvents(a);
    const b = reduceStream(a, { type: "events", events: demo.slice(20, 22) });
    expect(sameLine(a.events, b.events)).toBe(true);
    const fb = foldEvents(b);
    // The first item no new event touched is the very object of before.
    expect(fb.items[0]).toBe(fa.items[0]);
    const c = reduceStream(b, { type: "events", events: demo.slice(22) });
    expect(sameLine(b.events, c.events)).toBe(true);
    expect(foldEvents(c).items[0]).toBe(fa.items[0]);
    expect(c.events).toEqual(demo);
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

  it("does not show a state that never held the whole log", () => {
    const part = fixtureEvents("demo.jsonl")
      .slice(0, 10)
      .reduce<StreamState>(
        (s, event) => reduceStream(s, { type: "event", event }),
        { ...emptyStream, replayTo: 28 },
      );
    const s = restoreStream(part, 28);
    expect(s.lastSeq).toBe(10);
    expect(s.restored).toBeUndefined();
    expect(foldEvents(s).ended).toBe(false);
    // Once whole, it stays a transcript through later views.
    const whole = restoreStream(restoreStream(remembered(), 40), 40);
    expect(whole.restored).toBe(true);
  });

  it("does not bring back a hold: the new stream reads back anew", () => {
    const held = reduceStream(remembered(), { type: "reading" });
    expect(held.reading).toBe(true);
    expect(restoreStream(held, 40).reading).toBeUndefined();
  });

  it("keeps the remembered replayTo without a later summary seq", () => {
    expect(restoreStream(remembered()).replayTo).toBe(28);
    expect(restoreStream(remembered(), 20).replayTo).toBe(28);
  });
});
