import { useEffect, useState } from "react";

// REVEAL_GRACE is how long (ms) a page holds its content back for its first
// reads before it shows what it has, loading notes included.
export const REVEAL_GRACE = 800;

// useReveal says whether a page shows its content: once its first reads are
// in (ready), or once grace ms have passed without them, and from then on.
// Shown piece by piece as each read answers, a page opens through a row of
// loading notes and jumps at every answer; held back, it opens in one step.
export function useReveal(
  ready: boolean,
  grace: number = REVEAL_GRACE,
): boolean {
  const [shown, setShown] = useState(ready);
  if (ready && !shown) setShown(true);
  useEffect(() => {
    if (shown) return;
    const timer = setTimeout(() => setShown(true), grace);
    return () => clearTimeout(timer);
  }, [shown, grace]);
  return shown;
}
