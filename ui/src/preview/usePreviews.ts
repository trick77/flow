import { useCallback, useEffect, useRef, useState } from "react";

import { errorCode, listPreviews } from "../api";
import type { ErrorCode, Preview } from "../api/types.gen";
import { lastRead, useReadState, type ReadState } from "../shell/lastRead";

// POLL_MS: while someone looks at the ports (the header's list open, a card
// with a port on screen), a dev server started or stopped shows within this.
export const POLL_MS = 3000;
// IDLE_POLL_MS: otherwise; enough for the header's button to appear.
export const IDLE_POLL_MS = 15000;
// After a failed read the next comes after RETRY_MS, doubling per failure
// in a row up to RETRY_MAX_MS.
export const RETRY_MS = 3000;
export const RETRY_MAX_MS = 30000;
// FAILS_SHOWN: failures in a row before the state says error; a single blip
// keeps the last state (the button, the diff's page actions stay).
const FAILS_SHOWN = 2;

export type PreviewsState =
  | { kind: "loading" }
  // reads: the successful reads so far, counted from 1; a reader tells a
  // read taken after a moment of its own by it. 0: the ports an earlier view
  // read, this one has not yet.
  | { kind: "ready"; items: Preview[]; reads: number }
  | { kind: "error"; code: ErrorCode }
  // Previews are not set up on this server (not_implemented).
  | { kind: "off" };

// retryDelay is the wait before the next read after fails failures in a row.
export function retryDelay(fails: number): number {
  return Math.min(RETRY_MS * 2 ** Math.max(0, fails - 1), RETRY_MAX_MS);
}

// Held is what a read settled on. Without the count of reads: each view
// counts its own, and it would make every answer a new one.
type Held = { kind: "ready"; items: Preview[] } | { kind: "off" };

// The last answer per session.
const previewReads = lastRead<Held>({ sessionOf: (key) => key });

const readPorts = (sessionId: string): Promise<Held> =>
  listPreviews(sessionId).then(
    ({ items }) => ({ kind: "ready", items }),
    (err: unknown) => {
      if (errorCode(err) === "not_implemented") return { kind: "off" };
      throw err;
    },
  );

// warmPreviews reads the ports ahead of the view that shows them.
export function warmPreviews(sessionId: string): void {
  previewReads.once(sessionId, () => readPorts(sessionId));
}

export function usePreviewsReadState(sessionId: string): ReadState {
  return useReadState(previewReads, sessionId);
}

// usePreviews lists the session's preview ports and reads them again every
// POLL_MS (fast) or IDLE_POLL_MS while enabled and the page is visible. Until
// the first read it tells what an earlier view read. A failed read is tried
// again with a backoff (retryDelay); its own read saying off
// (not_implemented) stops it for good. refresh reads at once; so does a
// change to fast.
export function usePreviews(
  sessionId: string,
  enabled: boolean,
  fast = true,
): { state: PreviewsState; refresh: () => void } {
  const [state, setState] = useState<PreviewsState>({ kind: "loading" });
  const [hidden, setHidden] = useState(() => document.hidden);
  const [tick, setTick] = useState(0);
  // Counts on through an error: a card compares it with the count it
  // started at, and would not know the port until the old count is passed.
  const reads = useRef(0);

  useEffect(() => {
    const on = () => setHidden(document.hidden);
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);

  // Set during render, not at the mount alone: a view mounted before its
  // sandbox runs is enabled later.
  if (enabled && state.kind === "loading") {
    const held = previewReads.get(sessionId);
    if (held) setState(held.kind === "ready" ? { ...held, reads: 0 } : held);
  }

  // Not a held off: the server may have been set up since.
  const [off, setOff] = useState(false);
  useEffect(() => {
    if (!enabled || hidden || off) return;
    let live = true;
    let fails = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = () => {
      const known = previewReads.ticket(sessionId);
      readPorts(sessionId).then(
        (answer) => {
          if (!live) return;
          const now = known() ? previewReads.put(sessionId, answer) : answer;
          if (now.kind === "off") {
            setOff(true);
            setState(now);
            return;
          }
          fails = 0;
          reads.current++;
          setState({ ...now, reads: reads.current });
          timer = setTimeout(poll, fast ? POLL_MS : IDLE_POLL_MS);
        },
        (err: unknown) => {
          if (!live) return;
          if (known()) previewReads.fail(sessionId);
          fails++;
          if (fails >= FAILS_SHOWN)
            setState({ kind: "error", code: errorCode(err) });
          timer = setTimeout(poll, retryDelay(fails));
        },
      );
    };
    poll();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [sessionId, enabled, hidden, off, tick, fast]);

  // An error stays shown until a read succeeds.
  const refresh = useCallback(() => setTick((n) => n + 1), []);

  return { state, refresh };
}
