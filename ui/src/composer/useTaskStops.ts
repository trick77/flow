import { useEffect, useRef, useState } from "react";

import { errorCode, interruptTurn } from "../api";
import type { ErrorCode } from "../api/types.gen";
import { STOP_PENDING_MS } from "./catalog";

function without(s: ReadonlySet<string>, id: string): ReadonlySet<string> {
  if (!s.has(id)) return s;
  const next = new Set(s);
  next.delete(id);
  return next;
}

// useTaskStops stops a session's background tasks one by one through the
// provider; the turn and the other tasks go on. A stop the server took stays
// pending (stopping) until the task leaves ids, at most STOP_PENDING_MS (the
// provider may have dropped it); a failed one can be tried again at once.
// onError hears why, and null at the next try: the caller keeps it, the
// button may be gone by then.
export function useTaskStops(
  sessionId: string,
  ids: readonly string[],
  onError: (code: ErrorCode | null) => void,
) {
  const [stopping, setStopping] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  const mounted = useRef(true);

  // A task that left is stopped: its id goes (a later task with the same id
  // starts with a live button).
  const stale = [...stopping].filter((id) => !ids.includes(id));
  if (stale.length > 0) setStopping((s) => stale.reduce(without, s));

  useEffect(() => {
    const pending = timers.current;
    mounted.current = true;
    return () => {
      mounted.current = false;
      for (const timer of pending.values()) clearTimeout(timer);
      pending.clear();
    };
  }, []);

  const disarm = (id: string) => {
    clearTimeout(timers.current.get(id));
    timers.current.delete(id);
  };
  const release = (id: string) => {
    disarm(id);
    setStopping((s) => without(s, id));
  };

  // child: the task is a session started by this one, interrupted itself.
  const stop = (id: string, child?: string) => {
    disarm(id);
    setStopping((s) => new Set(s).add(id));
    onError(null);
    const sent =
      child !== undefined
        ? interruptTurn(child)
        : interruptTurn(sessionId, { taskId: id });
    sent.then(
      () => {
        if (!mounted.current) return;
        timers.current.set(
          id,
          setTimeout(() => release(id), STOP_PENDING_MS),
        );
      },
      (err: unknown) => {
        onError(errorCode(err));
        release(id);
      },
    );
  };
  return { stopping, stop };
}
