import { streamSessionEvents, type EventSourceCtor } from "../api";
import { isDurable } from "../contract/events";
import type { TypedEvent } from "../contract/events.gen";
import {
  emptyStream,
  reduceStream,
  restoreStream,
  type StreamState,
} from "./state";

// The sessions' event streams, outside React: a log can be read back before
// any view of its session shows (warmSession), and a session opened before
// shows at once and streams only what came since.

// How many streams are remembered with no connection open, the least recently
// used go first.
const cacheSize = 16;

// Live frames arriving within this many ms are applied as one: a burst is a
// few renders, not one per frame. A timer, not an animation frame: those
// stall in a background tab.
const batchMs = 16;

// A read-back is held back whole until the stream says it is over
// (stream.caught_up): the view goes from what it had to the log's end in one
// render, no turn of the past shows on the way. Without the marker (a sandbox
// still on an older flowd), a pause this long in the log's events ends the
// hold; live text does not count, an agent writing would keep it up for good.
const stallMs = 600;
// The longest a read-back is held, from its first frame: past it, what is
// held shows and the rest follows in batches, rather than nothing for as long
// as a huge log takes on a slow line. A warm read counts from its start: it
// must end even if no frame ever comes.
const holdMaxMs = 5000;

interface Viewer {
  // The state changed.
  notify: () => void;
  // Events were applied to the state.
  onEvents: (events: readonly TypedEvent[]) => void;
}

interface Connection {
  // Closes the stream and its timers; answers the durable events a read-back
  // still held.
  stop: () => TypedEvent[];
  // A view took a warm read over: it no longer closes by itself.
  take: () => void;
}

interface Entry {
  state: StreamState;
  viewers: Set<Viewer>;
  connection?: Connection;
}

// In the order of their use. An entry no longer in here was forgotten: it
// still serves its views, but nothing of it is remembered.
const entries = new Map<string, Entry>();

function touch(sessionId: string, entry: Entry): void {
  entries.delete(sessionId);
  entries.set(sessionId, entry);
}

function evict(): void {
  const idle = [...entries].filter(([, e]) => e.connection === undefined);
  for (const [id] of idle.slice(0, Math.max(0, idle.length - cacheSize))) {
    entries.delete(id);
  }
}

// The state a read of the session starts from. The log up to sinceSeq is read
// back, not news, a remembered state's gap up to there too (restoreStream).
function startState(
  remembered: StreamState | undefined,
  sinceSeq: number | undefined,
): StreamState {
  if (remembered !== undefined) return restoreStream(remembered, sinceSeq);
  return sinceSeq === undefined
    ? emptyStream
    : { ...emptyStream, replayTo: sinceSeq };
}

// The state a view joins an open connection with. Once caught up, what still
// comes is news to every view.
function joinState(state: StreamState, sinceSeq?: number): StreamState {
  if (
    state.caughtUp ||
    sinceSeq === undefined ||
    (state.replayTo !== undefined && sinceSeq <= state.replayTo)
  ) {
    return state;
  }
  return { ...state, replayTo: sinceSeq };
}

function setState(entry: Entry, state: StreamState): void {
  if (state === entry.state) return;
  entry.state = state;
  for (const v of [...entry.viewers]) v.notify();
}

// connect opens the entry's stream from its lastSeq on. A warm read closes
// again once its hold ends, unless a view took it over.
function connect(
  sessionId: string,
  entry: Entry,
  EventSource: EventSourceCtor | undefined,
  warm: boolean,
): Connection {
  type Timer = ReturnType<typeof setTimeout> | undefined;
  let queue: TypedEvent[] = [];
  // The live batch's window, the hold's pause, the hold's longest and a warm
  // read's longest.
  let timer: Timer;
  let stall: Timer;
  let cap: Timer;
  let deadline: Timer;
  // Every (re)opened stream reads the log back first.
  let reading = true;
  // The state says frames are held (StreamState.reading).
  let marked = false;
  // A hold of this stream ended on a pause: it sends no marker, as far as
  // known, and its next read-back is not held. A marker says otherwise.
  let markerless = false;

  const flush = () => {
    clearTimeout(timer);
    timer = undefined;
    // An empty batch still takes the mark off the state.
    if (queue.length === 0 && !marked) return;
    const events = queue;
    queue = [];
    marked = false;
    setState(entry, reduceStream(entry.state, { type: "events", events }));
    // Heard once applied, not on arrival.
    for (const v of [...entry.viewers]) v.onEvents(events);
  };
  const endHold = () => {
    reading = false;
    clearTimeout(stall);
    clearTimeout(cap);
    stall = cap = undefined;
    flush();
    if (entry.viewers.size === 0) release(sessionId, entry);
  };
  const close = streamSessionEvents(sessionId, {
    EventSource,
    after: entry.state.lastSeq,
    onOpen: () => {
      if (reading) {
        // The read-back broke before its end: the log's events stay held
        // for the next one (they do not come again), its live text is
        // stale.
        queue = queue.filter((e) => isDurable(e.kind));
      } else {
        flush();
        reading = !markerless;
      }
      setState(entry, reduceStream(entry.state, { type: "open" }));
    },
    onReset: (end) => {
      for (const t of [timer, stall, cap]) clearTimeout(t);
      timer = stall = cap = undefined;
      queue = [];
      marked = false;
      reading = true;
      setState(entry, startState(undefined, end));
    },
    onEvent: (event) => {
      queue.push(event);
      if (event.kind === "stream.caught_up") markerless = false;
      if (!reading) {
        timer ??= setTimeout(flush, batchMs);
        return;
      }
      if (event.kind === "stream.caught_up") {
        endHold();
        return;
      }
      if (!marked) {
        marked = true;
        setState(entry, reduceStream(entry.state, { type: "reading" }));
      }
      cap ??= setTimeout(endHold, holdMaxMs);
      if (stall === undefined || isDurable(event.kind)) {
        clearTimeout(stall);
        stall = setTimeout(() => {
          markerless = true;
          endHold();
        }, stallMs);
      }
    },
  });
  if (warm) deadline = setTimeout(endHold, holdMaxMs);
  return {
    stop: () => {
      close();
      for (const t of [timer, stall, cap, deadline]) clearTimeout(t);
      // A live batch still queued is not kept: it is streamed again.
      return reading ? queue.filter((e) => isDurable(e.kind)) : [];
    },
    take: () => clearTimeout(deadline),
  };
}

// release closes the entry's connection and remembers its state. What a
// read-back held so far is remembered with it: the next read goes on from
// there. Answers those events.
function release(sessionId: string, entry: Entry): TypedEvent[] {
  const held = entry.connection?.stop() ?? [];
  entry.connection = undefined;
  // With nothing held it still takes a read-back's mark off.
  entry.state = reduceStream(entry.state, { type: "events", events: held });
  if (entries.get(sessionId) === entry) {
    touch(sessionId, entry);
    evict();
  }
  return held;
}

export interface SessionStreamView {
  // The session's state for this view, the same object until it changes;
  // before attach, the one attach starts from.
  snapshot: () => StreamState;
  // Follows the stream until the returned function is called. A connection
  // already open (a warm read's) is taken over, not opened again.
  attach: (opts: Viewer & { EventSource?: EventSourceCtor }) => () => void;
}

// viewSession makes a view of the session, whose summary stands at sinceSeq.
// It changes nothing before attach: a render may be thrown away.
export function viewSession(
  sessionId: string,
  sinceSeq?: number,
): SessionStreamView {
  let attached: Entry | undefined;
  // The start state and what it was made from.
  let start:
    | { from: StreamState | undefined; open: boolean; state: StreamState }
    | undefined;
  const snapshot = (): StreamState => {
    if (attached !== undefined) return attached.state;
    const entry = entries.get(sessionId);
    const from = entry?.state;
    const open = entry?.connection !== undefined;
    if (start === undefined || start.from !== from || start.open !== open) {
      const state =
        open && from !== undefined
          ? joinState(from, sinceSeq)
          : startState(from, sinceSeq);
      start = { from, open, state };
    }
    return start.state;
  };
  return {
    snapshot,
    attach: ({ EventSource, notify, onEvents }) => {
      const state = snapshot();
      const viewer: Viewer = { notify, onEvents };
      const entry = entries.get(sessionId) ?? { state, viewers: new Set() };
      setState(entry, state);
      if (entry.connection === undefined) {
        entry.connection = connect(sessionId, entry, EventSource, false);
      } else {
        entry.connection.take();
      }
      entry.viewers.add(viewer);
      touch(sessionId, entry);
      attached = entry;
      return () => {
        if (!entry.viewers.delete(viewer)) return;
        attached = undefined;
        if (entry.viewers.size > 0) return;
        const held = release(sessionId, entry);
        // Attached again at once (StrictMode), the view goes on with the
        // state it had, not with a remembered one.
        start = { from: entry.state, open: false, state: entry.state };
        if (held.length > 0) onEvents(held);
      };
    },
  };
}

// warmSession reads the session's log back with no view, for the next view to
// show whole at once. Nothing to do while a connection is open, or with the
// whole log up to sinceSeq (the summary's lastSeq) remembered. Says whether it
// began a read.
export function warmSession(
  sessionId: string,
  opts: { sinceSeq?: number; EventSource?: EventSourceCtor } = {},
): boolean {
  const { sinceSeq, EventSource } = opts;
  const known = entries.get(sessionId);
  if (known !== undefined) {
    touch(sessionId, known);
    if (known.connection !== undefined) return false;
    const { caughtUp, restored, lastSeq } = known.state;
    if ((caughtUp || restored) && lastSeq >= (sinceSeq ?? 0)) return false;
  }
  const entry: Entry = {
    state: startState(known?.state, sinceSeq),
    viewers: new Set(),
  };
  entry.connection = connect(sessionId, entry, EventSource, true);
  touch(sessionId, entry);
  return true;
}

// cancelWarm ends a warm read no view took over; what it held is a head start
// for the next read.
export function cancelWarm(sessionId: string): void {
  const entry = entries.get(sessionId);
  if (entry?.connection === undefined || entry.viewers.size > 0) return;
  release(sessionId, entry);
}

// forgetSession drops what is remembered of the session for good: a view
// still attached goes on, but leaves nothing behind.
export function forgetSession(sessionId: string): void {
  const entry = entries.get(sessionId);
  if (entry === undefined) return;
  entries.delete(sessionId);
  if (entry.viewers.size === 0) entry.connection?.stop();
}

export function forgetAllSessions(): void {
  for (const id of [...entries.keys()]) forgetSession(id);
}
