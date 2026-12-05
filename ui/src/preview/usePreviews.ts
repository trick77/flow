import { useCallback, useEffect, useState } from "react";

import { errorCode, listPreviews } from "../api";
import type { ErrorCode, Preview } from "../api/types.gen";

// POLL_MS: while someone looks at the ports (the header's list open, a card
// with a port on screen), a dev server started or stopped shows within this.
export const POLL_MS = 3000;
// IDLE_POLL_MS: otherwise; enough for the header's button to appear.
export const IDLE_POLL_MS = 15000;

export type PreviewsState =
  | { kind: "loading" }
  | { kind: "ready"; items: Preview[] }
  | { kind: "error"; code: ErrorCode }
  // Previews are not set up on this server (not_implemented).
  | { kind: "off" };

// usePreviews lists the session's preview ports and reads them again every
// POLL_MS (fast) or IDLE_POLL_MS while enabled and the page is visible. An
// error stops the polling until refresh; off stops it for good. refresh
// reads at once; so does a change to fast.
export function usePreviews(
  sessionId: string,
  enabled: boolean,
  fast = true,
): { state: PreviewsState; refresh: () => void } {
  const [state, setState] = useState<PreviewsState>({ kind: "loading" });
  const [hidden, setHidden] = useState(() => document.hidden);
  const [tick, setTick] = useState(0);

  useEffect(() => {
    const on = () => setHidden(document.hidden);
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);

  const off = state.kind === "off";
  useEffect(() => {
    if (!enabled || hidden || off) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = () => {
      listPreviews(sessionId).then(
        (list) => {
          if (!live) return;
          setState({ kind: "ready", items: list.items });
          timer = setTimeout(poll, fast ? POLL_MS : IDLE_POLL_MS);
        },
        (err: unknown) => {
          if (!live) return;
          const code = errorCode(err);
          setState(
            code === "not_implemented"
              ? { kind: "off" }
              : { kind: "error", code },
          );
        },
      );
    };
    poll();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [sessionId, enabled, hidden, off, tick, fast]);

  const refresh = useCallback(() => {
    setState((s) => (s.kind === "error" ? { kind: "loading" } : s));
    setTick((n) => n + 1);
  }, []);

  return { state, refresh };
}
