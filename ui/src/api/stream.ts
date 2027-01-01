import { isDurable, parseEvent } from "../contract/events";
import type { TypedEvent } from "../contract/events.gen";
import type { AppEvent } from "./types.gen";

// The part of EventSource the streams use; tests inject a fake (jsdom has no
// EventSource).
export interface EventSourceLike {
  readonly readyState: number;
  addEventListener(type: string, listener: (ev: MessageEvent) => void): void;
  close(): void;
}

export type EventSourceCtor = new (url: string) => EventSourceLike;

// EventSource.CLOSED: the browser gave up (a non-200 answer, a dropped
// connection it will not retry); anything else it retries by itself with
// Last-Event-ID.
const CLOSED = 2;

const gaveUpListeners = new Set<() => void>();

// The streams waiting out a backoff, each by its redial. One stream that opens
// proves the server back (after a restart, a deploy): the others redial at
// once instead of sitting out a wait that has doubled while it was down. Once
// per outage only: a stream that fails on its own (a deleted session's 404)
// keeps its backoff, whatever other streams open in the meantime.
const backingOff = new Set<() => void>();

// forgetBackoffs drops them all (tests).
export function forgetBackoffs(): void {
  backingOff.clear();
}

// onStreamGaveUp calls fn whenever the browser gives up on a stream. An
// EventSource never shows the status that ended it, so a 401 (an expired
// session) looks like any other failure: the shell asks the session endpoint.
// Returns the unsubscribe.
export function onStreamGaveUp(fn: () => void): () => void {
  gaveUpListeners.add(fn);
  return () => {
    gaveUpListeners.delete(fn);
  };
}

const openedListeners = new Set<() => void>();

// onStreamOpened calls fn whenever a stream opens, its first time and after a
// reconnect: the server may be another build by then (a deploy restarts it).
// Returns the unsubscribe.
export function onStreamOpened(fn: () => void): () => void {
  openedListeners.add(fn);
  return () => {
    openedListeners.delete(fn);
  };
}

interface StreamOptions {
  EventSource?: EventSourceCtor;
  // First wait before recreating a closed stream; doubles up to maxBackoffMs.
  backoffMs?: number;
  maxBackoffMs?: number;
}

interface GenericStream<T> extends StreamOptions {
  url: (lastSeq: number) => string;
  eventName: string;
  parse: (data: string) => T | null;
  seqOf: (value: T) => number | undefined;
  onEvent: (value: T) => void;
  onOpen?: () => void;
  after?: number;
  // The log's end as a frame names it, if it does (0: no log).
  endOf?: (value: T) => number | undefined;
  // The log ends before what this stream delivered: it is read anew from its
  // start. Without it the stream goes on from where it was.
  onReset?: (end: number) => void;
}

function resolveCtor(ctor?: EventSourceCtor): EventSourceCtor | undefined {
  if (ctor) return ctor;
  // Looked up late: a bare EventSource reference throws where there is none.
  const g = globalThis as { EventSource?: EventSourceCtor };
  return g.EventSource;
}

// openStream keeps one EventSource open on url and hands every frame named
// eventName to onEvent. Frames with a seq are delivered once, in order: a seq
// at or below the last one seen is dropped (a replay after reconnect). When the
// browser gives up, the stream is recreated after a backoff from the last seq.
// The returned function closes it for good; later callbacks are muted.
function openStream<T>(o: GenericStream<T>): () => void {
  const Ctor = resolveCtor(o.EventSource);
  const base = o.backoffMs ?? 1000;
  const max = o.maxBackoffMs ?? 30000;
  let lastSeq = o.after ?? 0;
  let wait = base;
  let closed = false;
  let source: EventSourceLike | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  // Redialled by another stream's open since this one last opened: its next
  // failure waits out the full backoff.
  let nudged = false;

  const backOff = () => {
    timer = setTimeout(redial, wait);
    if (!nudged) backingOff.add(nudge);
    wait = Math.min(wait * 2, max);
  };

  // redial runs from its timer or, through nudge, from another stream's open;
  // a constructor that throws backs off again instead of leaving the stream
  // dead.
  const redial = () => {
    backingOff.delete(nudge);
    if (timer !== undefined) clearTimeout(timer);
    timer = undefined;
    try {
      connect();
    } catch {
      if (!closed) backOff();
    }
  };
  const nudge = () => {
    nudged = true;
    redial();
  };

  const connect = () => {
    if (closed || !Ctor) return;
    const es = new Ctor(o.url(lastSeq));
    source = es;
    es.addEventListener("open", () => {
      if (closed || source !== es) return;
      wait = base;
      nudged = false;
      o.onOpen?.();
      for (const fn of [...openedListeners]) fn();
      for (const other of [...backingOff]) other();
    });
    es.addEventListener(o.eventName, (ev) => {
      if (closed || source !== es) return;
      let value: T | null;
      try {
        value = o.parse(String(ev.data));
      } catch {
        return;
      }
      if (value === null) return;
      const seq = o.seqOf(value);
      if (seq !== undefined) {
        if (seq <= lastSeq) return;
        lastSeq = seq;
      }
      const end = o.onReset && o.endOf?.(value);
      if (end && end < lastSeq) {
        es.close();
        lastSeq = 0;
        o.onReset?.(end);
        redial();
        return;
      }
      o.onEvent(value);
    });
    es.addEventListener("error", () => {
      if (closed || source !== es || es.readyState !== CLOSED) return;
      es.close();
      gaveUpListeners.forEach((fn) => fn());
      backOff();
    });
  };

  connect();
  return () => {
    closed = true;
    backingOff.delete(nudge);
    if (timer !== undefined) clearTimeout(timer);
    source?.close();
  };
}

interface LogStreamOptions extends StreamOptions {
  // Resume after this seq (default 0: the whole log).
  after?: number;
  onEvent: (event: TypedEvent) => void;
  // Each (re)open: live blocks are stale until the next snapshot or delta.
  onOpen?: () => void;
  // A crash lost the log's last events, and others may have their seqs by now:
  // what was delivered is void, the log up to end and on comes again.
  onReset?: (end: number) => void;
}

// streamLogEvents follows an event log at path: SSE frames named "flow", one
// Flow event each; durable events deduped by seq, ephemeral ones passed
// through.
function streamLogEvents(path: string, opts: LogStreamOptions): () => void {
  return openStream<TypedEvent>({
    ...opts,
    url: (lastSeq) => (lastSeq > 0 ? `${path}?after=${lastSeq}` : path),
    eventName: "flow",
    parse: parseEvent,
    seqOf: (e) => (isDurable(e.kind) ? e.seq : undefined),
    endOf: (e) => (e.kind === "stream.caught_up" ? e.data.seq : undefined),
  });
}

// streamSessionEvents follows GET /api/sessions/{id}/events.
export function streamSessionEvents(
  sessionId: string,
  opts: LogStreamOptions,
): () => void {
  return streamLogEvents(
    `/api/sessions/${encodeURIComponent(sessionId)}/events`,
    opts,
  );
}

// streamChatEvents follows GET /api/chats/{id}/events, the session stream's
// wire format.
export function streamChatEvents(
  chatId: string,
  opts: LogStreamOptions,
): () => void {
  return streamLogEvents(
    `/api/chats/${encodeURIComponent(chatId)}/events`,
    opts,
  );
}

interface AppStreamOptions extends StreamOptions {
  onEvent: (event: AppEvent) => void;
  // Each (re)open: the stream has no replay, so reload the lists.
  onOpen?: () => void;
}

// streamAppEvents follows GET /api/events: SSE frames named "app", one
// AppEvent each, no seq.
export function streamAppEvents(opts: AppStreamOptions): () => void {
  return openStream<AppEvent>({
    ...opts,
    url: () => "/api/events",
    eventName: "app",
    parse: (data) => {
      const v: unknown = JSON.parse(data);
      return typeof v === "object" && v !== null && "kind" in v
        ? (v as AppEvent)
        : null;
    },
    seqOf: () => undefined,
  });
}
