import { useEffect, useRef } from "react";

import type { EventSourceCtor } from "../api";
import type { SessionSummary } from "../api/types.gen";
import { warmUsage } from "../composer/usagePopup";
import { warmDeploys } from "../deploy/useDeploys";
import { warmPreviews } from "../preview/usePreviews";
import { isChild, sectionOf } from "../sidebar/group";
import { cancelWarm, forgetSession, warmSession } from "../timeline";
import { viewSession } from "../timeline/sessionStreams";
import { warmDetail } from "./diffPanel";
import { forgetReads } from "./lastRead";
import { forgetTalks } from "./talks";

// What a session's view reads, read ahead of it: a click then finds its data.

type Opts = { EventSource?: EventSourceCtor };

// How many sessions count as read ahead, the longest ago go first: as many as
// the streams kept with no view (sessionStreams.ts), a log dropped there may
// be read again.
const MAX = 16;
// The sessions read ahead: the lastSeq they stood at, and whether the pointer
// (or the keyboard) alone began the read of the log: leaving the row again
// ends no other.
const warmed = new Map<string, { seq: number; hovered: boolean }>();

// releasedIn: the session has a release the owner deploys from its view, which
// then reads the deploy targets.
export const releasedIn = (s: Pick<SessionSummary, "course">): boolean =>
  s.course?.release !== undefined || s.course?.releases !== undefined;

// logRead: the session's log is held up to where its summary stands.
function logRead(sessionId: string, sinceSeq: number): boolean {
  const { caughtUp, restored, lastSeq } = viewSession(sessionId).snapshot();
  return (caughtUp || restored) === true && lastSeq >= sinceSeq;
}

// warmView reads all the session's view shows first, once per lastSeq.
// hovered: the owner rests on its row, cancelWarmView follows once they leave.
export function warmView(
  s: SessionSummary,
  { EventSource, hovered = false }: Opts & { hovered?: boolean } = {},
): void {
  const seq = s.lastSeq ?? 0;
  const was = warmed.get(s.id);
  if (was?.seq === seq) {
    // Wanted without the row now, too: it reads on.
    if (!hovered) was.hovered = false;
    return;
  }
  const began = warmSession(s.id, { sinceSeq: s.lastSeq, EventSource });
  warmed.delete(s.id);
  warmed.set(s.id, {
    seq,
    // A read already under way stays whose it was.
    hovered: hovered && (began || was?.hovered === true),
  });
  for (const oldest of warmed.keys()) {
    if (warmed.size <= MAX) break;
    warmed.delete(oldest);
  }
  warmDetail(s.worksIn || s.id);
  // A child is only looked at: its view shows neither.
  if (isChild(s)) return;
  warmPreviews(s.id);
  if (releasedIn(s)) warmDeploys(s.projectId);
  if (s.role === "orchestrator") warmUsage(s.id, { turns: true });
}

// cancelWarmView ends the log read a hover began and no view took over; one
// cut short may be read again.
export function cancelWarmView(sessionId: string): void {
  const was = warmed.get(sessionId);
  if (was === undefined) return;
  if (was.hovered) cancelWarm(sessionId);
  if (!logRead(sessionId, was.seq)) warmed.delete(sessionId);
}

// forgetView drops all that is held of a session that is gone.
export function forgetView(sessionId: string): void {
  forgetSession(sessionId);
  forgetReads(sessionId);
  forgetTalks(sessionId);
  warmed.delete(sessionId);
}

// How many waiting sessions are read ahead.
const WAITING = 3;
// How often the read under way is looked at, and how long the next one waits
// for it at most.
const LOOK_MS = 100;
const NEXT_MS = 3000;

// useWarmWaiting reads the sessions ahead that wait on the owner, the first
// ones of the list, one after the other. shownId: the one on screen, which
// reads by itself.
export function useWarmWaiting(
  sessions: readonly SessionSummary[],
  {
    enabled,
    shownId,
    EventSource,
  }: Opts & { enabled: boolean; shownId?: string },
): void {
  const waiting = sessions
    .filter((s) => sectionOf(s) === "needs" && s.id !== shownId)
    .slice(0, WAITING);
  const latest = useRef(waiting);
  useEffect(() => {
    latest.current = waiting;
  });
  // The list is a new one with every event: only what would be read counts.
  const key = waiting.map((s) => `${s.id}:${s.lastSeq ?? 0}`).join("\n");
  useEffect(() => {
    if (!enabled || key === "") return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = (i: number) => {
      const s = latest.current[i];
      if (s === undefined) return;
      warmView(s, { EventSource });
      const wait = (left: number) => {
        if (left <= 0 || logRead(s.id, s.lastSeq ?? 0)) read(i + 1);
        else timer = setTimeout(() => wait(left - LOOK_MS), LOOK_MS);
      };
      wait(NEXT_MS);
    };
    read(0);
    return () => clearTimeout(timer);
  }, [enabled, key, EventSource]);
}
