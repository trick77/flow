import { useCallback, useSyncExternalStore } from "react";

// ReadState is what is known of a key: nothing yet, an answer, or only that
// its read failed.
export type ReadState = "reading" | "answered" | "failed";

// LastRead keeps the last answer per key outside React, so a view opened
// again starts with it instead of its loading state.
export interface LastRead<T> {
  get(key: string): T | undefined;
  // put keeps the answer and returns what is kept: the value held before when
  // the new one is deep-equal to it (the same reference re-renders nothing),
  // else the new one.
  put(key: string, value: T): T;
  // fail marks a key whose read failed; a key holding an answer stays
  // answered.
  fail(key: string): void;
  state(key: string): ReadState;
  // ticket is taken before a read. It says false once the key was forgotten
  // since: the answer is then dropped, not put.
  ticket(key: string): () => boolean;
  // once runs read for key unless one is in flight for it, and keeps its
  // answer or marks its failure.
  once(key: string, read: () => Promise<T>): void;
  subscribe(listener: () => void): () => void;
}

const MAX = 32;

type Entry<T> = { value: T } | "failed";
type Ticket = { valid: boolean };

interface Store {
  forget(sessionId: string): void;
  clear(): void;
}
const stores: Store[] = [];

// equal compares JSON-like values by structure.
function equal(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (
    typeof a !== "object" ||
    typeof b !== "object" ||
    a === null ||
    b === null ||
    Array.isArray(a) !== Array.isArray(b)
  )
    return false;
  const x = a as Record<string, unknown>;
  const y = b as Record<string, unknown>;
  const keys = Object.keys(x);
  return (
    keys.length === Object.keys(y).length &&
    keys.every((k) => k in y && equal(x[k], y[k]))
  );
}

// lastRead makes a store of at most max keys, the least recently put out
// first. sessionOf names the session a key belongs to: forgetReads drops it
// with that session.
export function lastRead<T>({
  max = MAX,
  sessionOf,
}: {
  max?: number;
  sessionOf?: (key: string) => string | undefined;
} = {}): LastRead<T> {
  // Both in the order of their last write, the oldest first.
  const entries = new Map<string, Entry<T>>();
  const tickets = new Map<string, Ticket>();
  const inFlight = new Map<string, Ticket>();
  const listeners = new Set<() => void>();
  const notify = () => listeners.forEach((l) => l());

  const write = (key: string, entry: Entry<T>) => {
    entries.delete(key);
    entries.set(key, entry);
    for (const oldest of entries.keys()) {
      if (entries.size <= max) break;
      entries.delete(oldest);
    }
  };

  const ticketOf = (key: string): Ticket => {
    const ticket = tickets.get(key) ?? { valid: true };
    tickets.delete(key);
    tickets.set(key, ticket);
    // One that falls out could no longer be told of a forget: its answer
    // counts as forgotten.
    for (const [oldest, t] of tickets) {
      if (tickets.size <= max) break;
      t.valid = false;
      tickets.delete(oldest);
    }
    return ticket;
  };

  const drop = (match: (key: string) => boolean): boolean => {
    let dropped = false;
    for (const [key, ticket] of tickets) {
      if (!match(key)) continue;
      ticket.valid = false;
      tickets.delete(key);
    }
    for (const key of inFlight.keys()) if (match(key)) inFlight.delete(key);
    for (const key of entries.keys())
      if (match(key)) dropped = entries.delete(key) || dropped;
    return dropped;
  };

  const store: LastRead<T> = {
    get(key) {
      const entry = entries.get(key);
      return entry === undefined || entry === "failed"
        ? undefined
        : entry.value;
    },
    put(key, value) {
      const was = entries.get(key);
      const same =
        was !== undefined && was !== "failed" && equal(was.value, value);
      const kept = same ? was.value : value;
      write(key, { value: kept });
      if (!same) notify();
      return kept;
    },
    fail(key) {
      if (entries.has(key)) return;
      write(key, "failed");
      notify();
    },
    state(key) {
      const entry = entries.get(key);
      if (entry === undefined) return "reading";
      return entry === "failed" ? "failed" : "answered";
    },
    ticket(key) {
      const ticket = ticketOf(key);
      return () => ticket.valid;
    },
    once(key, read) {
      if (inFlight.has(key)) return;
      const ticket = ticketOf(key);
      inFlight.set(key, ticket);
      // A forget may have let another read start for the key meanwhile.
      const done = () => {
        if (inFlight.get(key) === ticket) inFlight.delete(key);
      };
      read().then(
        (value) => {
          done();
          if (ticket.valid) store.put(key, value);
        },
        () => {
          done();
          if (ticket.valid) store.fail(key);
        },
      );
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  stores.push({
    forget(sessionId) {
      if (sessionOf && drop((key) => sessionOf(key) === sessionId)) notify();
    },
    // Tells nobody: a view still mounted at a test's end would render outside
    // act.
    clear() {
      drop(() => true);
    },
  });
  return store;
}

// useReadState follows a key's read state; without a key there is nothing to
// wait for.
export function useReadState<T>(
  store: LastRead<T>,
  key: string | undefined,
): ReadState {
  return useSyncExternalStore(
    store.subscribe,
    useCallback(
      () => (key === undefined ? "answered" : store.state(key)),
      [store, key],
    ),
  );
}

// forgetReads drops all that is held of a session, the answers of reads still
// on their way too.
export function forgetReads(sessionId: string): void {
  for (const s of stores) s.forget(sessionId);
}

// clearReads empties every store, for tests.
export function clearReads(): void {
  for (const s of stores) s.clear();
}
