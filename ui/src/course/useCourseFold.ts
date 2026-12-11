import { useCallback, useState } from "react";

import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";

// KEEP bounds what the browser holds: sessions go (archived, deleted) and no
// one tells this store, so the oldest choices fall out instead.
const KEEP = 50;

// readFolds takes what the browser kept: session id → folded, in the order
// the owner chose. Anything else reads as nothing chosen.
function readFolds(): [string, boolean][] {
  try {
    const v: unknown = JSON.parse(readStored(STORAGE_KEYS.courseFolds) ?? "[]");
    if (!Array.isArray(v)) return [];
    return v.filter(
      (e): e is [string, boolean] =>
        Array.isArray(e) &&
        e.length === 2 &&
        typeof e[0] === "string" &&
        typeof e[1] === "boolean",
    );
  } catch {
    return [];
  }
}

// useCourseFold is whether a session's course is folded away, kept per
// browser and session. byDefault holds until the owner toggles it.
export function useCourseFold(
  sessionId: string,
  byDefault: boolean,
): [folded: boolean, toggle: () => void] {
  const [chosen, setChosen] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(readFolds()),
  );
  const folded = chosen[sessionId] ?? byDefault;
  const toggle = useCallback(() => {
    // Read again: another tab or session view may have written since.
    const kept = readFolds().filter(([id]) => id !== sessionId);
    const next: [string, boolean][] = [...kept, [sessionId, !folded]];
    const bounded = next.slice(-KEEP);
    writeStored(STORAGE_KEYS.courseFolds, JSON.stringify(bounded));
    setChosen(Object.fromEntries(bounded));
  }, [sessionId, folded]);
  return [folded, toggle];
}
