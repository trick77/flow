import { useEffect, useRef, useState } from "react";

import type {
  Course,
  SessionSummary,
  SessionUsage,
  SessionStatus,
} from "../api/types.gen";
import { useUsageRead, type UsageReading } from "../composer/usagePopup";
import { stepKey } from "../course/model";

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

// What the running turn did since the last read shows this late at most.
const POLL_MS = 30_000;

// RunWork is what moves the figures while a turn runs: the course, the running
// subagent calls (liveAgents) and whether the session works.
export interface RunWork {
  course?: Course;
  live?: ReadonlyMap<string, unknown>;
  working?: boolean;
}

// useRunUsage reads the session's usage with its turns on mount, after each
// own turn end (useUsageRead with its retries) and whenever a started session
// leaves status "working"; for the running turn's estimate also once a step
// changes its state, a subagent call ends, and every POLL_MS while the session
// or one it started works. A failed read keeps the last figures, marks them
// stale and failed; the next trigger reads again.
export function useRunUsage(
  sessionId: string,
  ends: number,
  justEnded: boolean,
  started: readonly SessionSummary[],
  { course, live, working = false }: RunWork = {},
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
  const { state, refresh } = reading;

  // One read each, no retries: these tell of no new turn to wait for.
  const steps = (course?.steps ?? [])
    .map((s) => `${stepKey(s)} ${s.state} ${s.round}`)
    .join("\n");
  const last = useRef({ steps, live });
  useEffect(() => {
    const was = last.current;
    last.current = { steps, live };
    const ended = [...(was.live?.keys() ?? [])].some((id) => !live?.has(id));
    if (was.steps !== steps || ended) refresh();
  }, [steps, live, refresh]);

  const polls = working || started.some((s) => s.status === "working");
  useEffect(() => {
    if (!polls) return;
    const timer = setInterval(refresh, POLL_MS);
    return () => clearInterval(timer);
  }, [polls, refresh]);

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
