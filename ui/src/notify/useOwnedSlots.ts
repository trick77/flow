import { useCallback, useEffect, useRef } from "react";

import { clear } from "./store";

// useOwnedSlots takes a component's slots down when it goes away, and a
// slot it no longer names (another session, a message gone from the queue)
// at once: a failure tied to one view does not outlive it. Slots still
// named keep their notice. A new array each render is fine. The returned
// owns says whether a slot is still the component's (mounted, still named):
// an answer arriving later shows its failure only then, else nobody would
// take it down.
export function useOwnedSlots(...ids: string[]): (id: string) => boolean {
  const key = ids.join("\n");
  const owned = useRef<string[]>([]);
  useEffect(() => {
    const now = key === "" ? [] : key.split("\n");
    for (const id of owned.current) if (!now.includes(id)) clear(id);
    owned.current = now;
  }, [key]);
  // The unmount's clear waits a microtask: StrictMode's trial unmount
  // mounts again at once, and that is no leaving (a failure told while
  // mounting stays).
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      queueMicrotask(() => {
        if (mounted.current) return;
        for (const id of owned.current) clear(id);
        owned.current = [];
      });
    };
  }, []);
  return useCallback(
    (id: string) => mounted.current && owned.current.includes(id),
    [],
  );
}
