import { useEffect, useReducer, useRef } from "react";

import { streamSessionEvents, type EventSourceCtor } from "../api";
import { isDurable } from "../contract/events";
import type { SessionStatus, TypedEvent } from "../contract/events.gen";
import {
  emptyStream,
  reduceStream,
  restoreStream,
  type StreamState,
} from "./state";

// The streams of the sessions open last, as they stood when their view went
// away: reopening one shows it at once and streams only what came since.
const cacheSize = 8;
const cache = new Map<string, StreamState>();

function cached(sessionId: string): StreamState | undefined {
  const s = cache.get(sessionId);
  if (s !== undefined) {
    cache.delete(sessionId);
    cache.set(sessionId, s);
  }
  return s;
}

function remember(sessionId: string, state: StreamState): void {
  cache.delete(sessionId);
  cache.set(sessionId, state);
  while (cache.size > cacheSize) {
    const oldest = cache.keys().next().value;
    if (oldest === undefined) break;
    cache.delete(oldest);
  }
}

// clearSessionStreamCache forgets every remembered stream (tests).
export function clearSessionStreamCache(): void {
  cache.clear();
}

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
// as a huge log takes on a slow line.
const holdMaxMs = 5000;

// useSessionStream follows one session's event stream for as long as the
// component lives; mount it with key={sessionId} so a switch starts afresh,
// from the remembered state of that session if there is one.
// onStatus hears each session.status past sinceSeq (the summary's lastSeq):
// the stream replays the log from its start, and a status the row has
// mirrored already, or overruled (a turn cut off by a sandbox stop), must not
// overwrite the row's.
export function useSessionStream(
  sessionId: string,
  opts: {
    EventSource?: EventSourceCtor;
    onStatus?: (status: SessionStatus) => void;
    sinceSeq?: number;
  } = {},
): StreamState {
  // The log up to sinceSeq as it was at mount is read back, not news, a
  // remembered state's gap up to there too (restoreStream).
  const [state, dispatch] = useReducer(
    reduceStream,
    { sessionId, replayTo: opts.sinceSeq },
    ({ sessionId, replayTo }): StreamState => {
      const s = cached(sessionId);
      if (s !== undefined) return restoreStream(s, replayTo);
      return replayTo === undefined
        ? emptyStream
        : { ...emptyStream, replayTo };
    },
  );
  const latest = useRef(state);
  const onStatus = useRef(opts.onStatus);
  const sinceSeq = useRef(opts.sinceSeq ?? 0);
  useEffect(() => {
    latest.current = state;
    onStatus.current = opts.onStatus;
    sinceSeq.current = opts.sinceSeq ?? 0;
  });
  const { EventSource } = opts;
  useEffect(() => {
    type Timer = ReturnType<typeof setTimeout> | undefined;
    let queue: TypedEvent[] = [];
    // The live batch's window, the hold's pause and the hold's longest.
    let timer: Timer;
    let stall: Timer;
    let cap: Timer;
    // Every (re)opened stream reads the log back first.
    let reading = true;
    // The state says frames are held (StreamState.reading).
    let marked = false;
    // A hold of this stream ended on a pause: it sends no marker, as far as
    // known, and its next read-back is not held. A marker says otherwise.
    let markerless = false;
    // Heard once applied, not on arrival.
    const hear = (events: readonly TypedEvent[]) => {
      for (const event of events) {
        if (
          event.kind === "session.status" &&
          (event.seq ?? Infinity) > sinceSeq.current
        ) {
          onStatus.current?.(event.data.status);
        }
      }
    };
    const flush = () => {
      if (timer !== undefined) clearTimeout(timer);
      timer = undefined;
      // An empty batch still takes the mark off the state.
      if (queue.length === 0 && !marked) return;
      const events = queue;
      queue = [];
      marked = false;
      dispatch({ type: "events", events });
      hear(events);
    };
    const endHold = () => {
      reading = false;
      if (stall !== undefined) clearTimeout(stall);
      if (cap !== undefined) clearTimeout(cap);
      stall = cap = undefined;
      flush();
    };
    const close = streamSessionEvents(sessionId, {
      EventSource,
      after: latest.current.lastSeq,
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
        dispatch({ type: "open" });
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
          dispatch({ type: "reading" });
        }
        cap ??= setTimeout(endHold, holdMaxMs);
        if (stall === undefined || isDurable(event.kind)) {
          if (stall !== undefined) clearTimeout(stall);
          stall = setTimeout(() => {
            markerless = true;
            endHold();
          }, stallMs);
        }
      },
    });
    return () => {
      close();
      for (const t of [timer, stall, cap]) {
        if (t !== undefined) clearTimeout(t);
      }
      // What a read-back held so far is remembered: the next view reads on
      // from there. A live batch still queued is not, it is streamed again.
      const held = reading ? queue.filter((e) => isDurable(e.kind)) : [];
      remember(
        sessionId,
        held.length === 0
          ? latest.current
          : reduceStream(latest.current, { type: "events", events: held }),
      );
      hear(held);
    };
  }, [sessionId, EventSource]);
  return state;
}
