import { useState } from "react";

import type {
  SessionSummary,
  SessionUsage,
  SessionStatus,
} from "../api/types.gen";
import { useUsageRead, type UsageReading } from "../composer/usagePopup";

// RunUsage is the usage the factory view works from: the last figures read,
// whether they are stale (the latest read failed and the old figures stay),
// and whether the latest read failed. reading is what it all comes from, for
// the cost popover to share.
export interface RunUsage {
  usage?: SessionUsage;
  stale: boolean;
  failed: boolean;
  reading: UsageReading;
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

  const reading = useUsageRead(sessionId, ends + childEnds, justEnded, {
    turns: true,
  });
  const { state } = reading;

  if (state.state === "loading") {
    return { reading, stale: false, failed: false };
  }
  if (state.state === "failed") {
    return { reading, stale: false, failed: true };
  }
  return {
    reading,
    usage: state.usage,
    stale: state.stale,
    failed: state.stale,
  };
}
