import { useEffect, useState, useSyncExternalStore } from "react";

import { errorCode, sandboxAction } from "../api";
import type { ErrorCode } from "../api/types.gen";

// startingFor is the sandbox state (its key) a start was asked from, shared
// by every Start button: the sidebar's line, the session's notice and the
// review panel show at once, and a second button would send a second start
// that the bring-up's lock refuses (sandbox_busy).
let startingFor: string | null = null;
const listeners = new Set<() => void>();

function setStartingFor(key: string | null) {
  if (startingFor === key) return;
  startingFor = key;
  listeners.forEach((l) => l());
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

// useSandboxStart is the Start button of a sandbox that does not run. key
// names the sandbox's state as the app stream gave it (state:busy): starting
// holds until it moves on; failed is the error a refused start gave this
// button.
export function useSandboxStart(key: string): {
  starting: boolean;
  failed: ErrorCode | null;
  start: () => void;
} {
  const shared = useSyncExternalStore(subscribe, () => startingFor);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  // A new state ends the start it was asked from.
  useEffect(() => {
    if (startingFor !== null && startingFor !== key) setStartingFor(null);
  }, [key]);
  const start = () => {
    setStartingFor(key);
    setFailed(null);
    sandboxAction("start").catch((err: unknown) => {
      setFailed(errorCode(err));
      if (startingFor === key) setStartingFor(null);
    });
  };
  return { starting: shared === key, failed, start };
}
