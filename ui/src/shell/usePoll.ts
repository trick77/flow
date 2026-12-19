import { useEffect } from "react";

// usePoll calls read at once, then every everyMs while the tab is visible,
// and again as soon as it shows: a hidden tab asks nothing. A read still out
// is not asked again. read gets current, false once the read or the
// component changed: its answer is dropped then. read null: nothing is read;
// everyMs null: read once, no polling. immediate false: the first read waits
// for the first tick (the caller read already).
export function usePoll(
  read: ((current: () => boolean) => Promise<unknown>) | null,
  everyMs: number | null,
  immediate = true,
): void {
  useEffect(() => {
    if (!read) return;
    let alive = true;
    let out = false;
    const current = () => alive;
    const ask = () => {
      if (out) return;
      out = true;
      void read(current)
        .catch(() => undefined)
        .finally(() => {
          out = false;
        });
    };
    if (immediate) ask();
    if (everyMs === null) {
      return () => {
        alive = false;
      };
    }
    const tick = () => {
      if (!document.hidden) ask();
    };
    const timer = setInterval(tick, everyMs);
    document.addEventListener("visibilitychange", tick);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [read, everyMs, immediate]);
}
