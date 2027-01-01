import { isDurable } from "../contract/events";
import type { OpenBlock, TypedEvent } from "../contract/events.gen";

// StreamState is what a session's event stream has delivered so far: the
// durable events in seq order and the text of blocks still being written.
export interface StreamState {
  events: TypedEvent[];
  lastSeq: number;
  // Open assistant blocks, in the order they started.
  live: OpenBlock[];
  // Blocks whose durable assistant.text has arrived; later deltas for them
  // are stale.
  done: Record<string, true>;
  // The session's last seq when it was opened: the stream reads the log back
  // up to there first, and that replay is not news (the live region stays
  // quiet through it).
  replayTo?: number;
  // The stream said it has read the log to its end (stream.caught_up): what
  // it holds is the transcript so far. Kept across reconnects.
  caughtUp?: true;
  // The state was remembered from an earlier view of the session: it shows at
  // once, while the new stream reads back what came since. Kept across
  // reconnects.
  restored?: true;
  // Frames of a read-back have arrived and are held back until it ends
  // (useSessionStream): the state is behind the stream, not at rest. Gone
  // with the events that end the hold.
  reading?: true;
}

export const emptyStream: StreamState = {
  events: [],
  lastSeq: 0,
  live: [],
  done: {},
};

// Each events array reduceStream makes carries the line of appends it comes
// from: two arrays of one line hold the same events up to the shorter one's
// end, unless one was built from a state the other never passed through. The
// fold checks that with the line and the last event it folded, not event by
// event. An array of no line (built elsewhere) is compared in full.
const lines = new WeakMap<readonly TypedEvent[], object>();

export function sameLine(
  a: readonly TypedEvent[],
  b: readonly TypedEvent[],
): boolean {
  const line = lines.get(a);
  return line !== undefined && line === lines.get(b);
}

type StreamAction =
  | { type: "event"; event: TypedEvent }
  // Several frames at once, in the order they came: the same state as each
  // applied as an event, with one new events array for all of them.
  | { type: "events"; events: readonly TypedEvent[] }
  // The stream (re)opened: open blocks are unknown until the next snapshot
  // or delta.
  | { type: "open" }
  // Frames of a read-back are held back: more is on its way.
  | { type: "reading" };

// restoreStream brings back a remembered state for a new view of its
// session, whose summary stands at sinceSeq: what came between the state's
// lastSeq and there is read back, not news, until the new stream says
// stream.caught_up. Open blocks are unknown until the next snapshot or delta,
// as after a reconnect.
export function restoreStream(
  state: StreamState,
  sinceSeq?: number,
): StreamState {
  const next: StreamState = { ...reduceStream(state, { type: "open" }) };
  // A state that never held the whole log (its view went away mid
  // read-back) is a head start, not a transcript to show.
  if (state.caughtUp || state.restored) next.restored = true;
  delete next.caughtUp;
  delete next.reading;
  if (
    sinceSeq !== undefined &&
    (state.replayTo === undefined || sinceSeq > state.replayTo)
  ) {
    next.replayTo = sinceSeq;
  }
  return next;
}

// reduceStream applies frames. Durable events at or below lastSeq are
// replays and dropped; the stream helper drops them already, this keeps the
// state right whatever feeds it.
export function reduceStream(
  state: StreamState,
  action: StreamAction,
): StreamState {
  if (action.type === "open") {
    return state.live.length === 0 ? state : { ...state, live: [] };
  }
  if (action.type === "reading") {
    return state.reading ? state : { ...state, reading: true };
  }
  const batch = action.type === "event" ? [action.event] : action.events;
  const appended: TypedEvent[] = [];
  let next = state;
  if (state.reading) {
    next = { ...state };
    delete next.reading;
  }
  // One copy of done for the whole batch: a copy per block makes reading a
  // long log back quadratic.
  let copy: StreamState["done"] | undefined;
  const ownDone = () => (copy ??= { ...state.done });
  for (const e of batch) next = step(next, e, appended, ownDone);
  if (appended.length === 0) return next;
  const events = state.events.concat(appended);
  // An empty log starts a line of its own: emptyStream is shared.
  lines.set(events, (state.events.length > 0 && lines.get(state.events)) || {});
  return { ...next, events };
}

// step applies one frame but for the events array: a durable event goes to
// appended, the caller adds them all at once. ownDone gives the batch's own
// copy of done, the only one to write to.
function step(
  state: StreamState,
  e: TypedEvent,
  appended: TypedEvent[],
  ownDone: () => StreamState["done"],
): StreamState {
  if (isDurable(e.kind)) {
    const seq = e.seq ?? state.lastSeq + 1;
    if (seq <= state.lastSeq) return state;
    appended.push(e);
    const next: StreamState = { ...state, lastSeq: seq };
    if (e.kind === "assistant.text") {
      const id = e.data.blockId;
      next.live = state.live.filter((b) => b.blockId !== id);
      next.done = ownDone();
      next.done[id] = true;
    }
    // A turn that ended (lost, interrupted, the agent gone mid-stream) writes
    // no more of its open blocks: what was half streamed is not live text
    // under the turns that follow. Late deltas for them are stale.
    if (e.kind === "turn.ended" && state.live.length > 0) {
      next.live = [];
      next.done = ownDone();
      for (const b of state.live) next.done[b.blockId] = true;
    }
    return next;
  }
  switch (e.kind) {
    case "assistant.text_delta": {
      const { blockId, text } = e.data;
      // A subagent's text shows under its subagent's row once written, not
      // as the agent's text streaming at the bottom.
      if (e.parentTool !== undefined) return state;
      if (state.done[blockId]) return state;
      const i = state.live.findIndex((b) => b.blockId === blockId);
      const live =
        i < 0
          ? [...state.live, { blockId, text }]
          : state.live.map((b, j) =>
              j === i ? { blockId, text: b.text + text } : b,
            );
      return { ...state, live };
    }
    case "live.snapshot":
      return {
        ...state,
        live: e.data.blocks.filter((b) => !state.done[b.blockId]),
      };
    case "stream.caught_up":
      return state.caughtUp ? state : { ...state, caughtUp: true };
    default:
      // tool.progress and future ephemeral kinds: nothing to keep.
      return state;
  }
}
