import { useEffect, useRef } from "react";

import type { SessionSummary } from "../api/types.gen";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";
import { nest, shipped } from "./group";

type Tidied = Record<string, string>;

// readTidied is what this browser set aside by itself: session id → its last
// activity then. Anything else stored reads as nothing.
function readTidied(): Tidied {
  try {
    const v: unknown = JSON.parse(readStored(STORAGE_KEYS.autoDone) ?? "{}");
    if (typeof v !== "object" || v === null || Array.isArray(v)) return {};
    return Object.fromEntries(
      Object.entries(v).filter(
        (e): e is [string, string] => typeof e[1] === "string",
      ),
    );
  } catch {
    return {};
  }
}

// useAutoDone marks a session done when the owner goes on to another one and
// nothing is left of it (shipped): what is out needs no tidying by hand. Once
// per state of the session: one the owner took back (Undo, Reopen) stays
// until it has worked again. tidy marks it done, false when it could not.
export function useAutoDone(
  sessions: readonly SessionSummary[],
  selectedId: string | undefined,
  tidy: (sessionId: string) => boolean,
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
    if (left === undefined || !shipped(left)) return;
    const { id, lastActivityAt } = left.session;
    const tidied = readTidied();
    if (tidied[id] === lastActivityAt || !tidy(id)) return;
    const listed = new Set(sessions.map((s) => s.id));
    const kept = Object.entries(tidied).filter(([k]) => listed.has(k));
    writeStored(
      STORAGE_KEYS.autoDone,
      JSON.stringify({ ...Object.fromEntries(kept), [id]: lastActivityAt }),
    );
  }, [sessions, selectedId, tidy]);
}
