import { useEffect, useReducer, useRef } from "react";

import { streamSessionEvents, type EventSourceCtor } from "../api";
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
// still on an older flowd), a pause this long in the frames ends the hold.
const stallMs = 600;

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
    let queue: TypedEvent[] = [];
    let timer: ReturnType<typeof setTimeout> | undefined;
    // Every (re)opened stream reads the log back first.
    let reading = true;
    const flush = () => {
      if (timer !== undefined) clearTimeout(timer);
      timer = undefined;
      if (queue.length === 0) return;
      const events = queue;
      queue = [];
      dispatch({ type: "events", events });
      // Heard once applied, not on arrival: frames still queued at unmount
      // are dropped and come again on the next mount.
      for (const event of events) {
        if (
          event.kind === "session.status" &&
          (event.seq ?? Infinity) > sinceSeq.current
        ) {
          onStatus.current?.(event.data.status);
        }
      }
    };
    const close = streamSessionEvents(sessionId, {
      EventSource,
      after: latest.current.lastSeq,
      onOpen: () => {
        // What a broken stream left held does not come again.
        flush();
        reading = true;
        dispatch({ type: "open" });
      },
      onEvent: (event) => {
        queue.push(event);
        if (!reading) {
          timer ??= setTimeout(flush, batchMs);
          return;
        }
        if (event.kind === "stream.caught_up") {
          reading = false;
          flush();
          return;
        }
        if (queue.length === 1) dispatch({ type: "reading" });
        if (timer !== undefined) clearTimeout(timer);
        timer = setTimeout(() => {
          reading = false;
          flush();
        }, stallMs);
      },
    });
    return () => {
      close();
      if (timer !== undefined) clearTimeout(timer);
      remember(sessionId, latest.current);
    };
  }, [sessionId, EventSource]);
  return state;
}
