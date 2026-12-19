import { useState } from "react";

import type {
  SessionSummary,
  SessionUsage,
  SessionStatus,
} from "../api/types.gen";
import { useUsageRead } from "../composer/usagePopup";

// RunUsage is the usage the factory view works from: the last figures read,
// whether they are stale (the latest read failed and the old figures stay),
// and whether the latest read failed.
export interface RunUsage {
  usage?: SessionUsage;
  stale: boolean;
  failed: boolean;
}

// useRunUsage reads the session's usage with its turns on mount, after each
// own turn end (useUsageRead with its retries) and whenever a started session
// leaves status "working". A failed read keeps the last figures, marks them
// stale and failed; the next trigger reads again. It polls nothing.
export function useRunUsage(
  sessionId: string,
  ends: number,
  justEnded: boolean,
  started: readonly SessionSummary[],
): RunUsage {
  const [seen, setSeen] = useState<ReadonlyMap<string, SessionStatus>>(
    () => new Map(),
  );
  const [childEnds, setChildEnds] = useState(0);

  const next = new Map<string, SessionStatus>();
  let changed = false;
  let left = false;
  for (const s of started) {
    next.set(s.id, s.status);
    const was = seen.get(s.id);
    if (was !== s.status) changed = true;
    if (was === "working" && s.status !== "working") left = true;
  }
  // Adjust the remembered statuses when the list changed (React's "storing
  // information from previous renders"): a session that leaves working bumps
  // the read trigger.
  if (changed) {
    setSeen(next);
    if (left) setChildEnds((n) => n + 1);
  }

  const state = useUsageRead(sessionId, ends + childEnds, justEnded, {
    turns: true,
  });

  if (state.state === "loading") {
    return { stale: false, failed: false };
  }
  if (state.state === "failed") {
    return { stale: false, failed: true };
  }
  return {
    usage: state.usage,
    stale: state.stale,
    failed: state.stale,
  };
}
