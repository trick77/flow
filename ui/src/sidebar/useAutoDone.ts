import { useEffect, useRef } from "react";

import type { SessionSummary } from "../api/types.gen";
import { nest, shipped } from "./group";

// useAutoDone marks a session done when the owner goes on to another one and
// nothing is left of it (shipped): what is out needs no tidying by hand.
// selectedId is the session that shows, undefined while a page does: the one
// shown before it still counts as the last.
export function useAutoDone(
  sessions: readonly SessionSummary[],
  selectedId: string | undefined,
  tidy: (sessionId: string) => void,
): void {
  // The main session last shown.
  const shown = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (selectedId === undefined || selectedId === shown.current) return;
    const rows = nest(sessions);
    const now = rows.find(
      (r) =>
        r.session.id === selectedId ||
        r.children.some((c) => c.id === selectedId),
    )?.session.id;
    if (now === undefined || now === shown.current) return;
    const left = rows.find((r) => r.session.id === shown.current);
    shown.current = now;
    if (left && shipped(left)) tidy(left.session.id);
  }, [sessions, selectedId, tidy]);
}
