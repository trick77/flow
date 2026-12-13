import type { SessionStatus, SessionSummary } from "../api/types.gen";

const statusKeys = {
  approval: "statusApproval",
  question: "statusQuestion",
  plan: "statusPlan",
  working: "statusWorking",
  queued: "statusQueued",
  done: "statusDone",
  failed: "statusFailed",
  idle: "statusIdle",
} as const satisfies Record<SessionStatus, string>;

export type StatusKey = (typeof statusKeys)[SessionStatus];

// Shown is what the sidebar needs to place and word a session.
export type Shown = Pick<SessionSummary, "status"> &
  Partial<Pick<SessionSummary, "backgroundTasks">>;

// shownStatus is the status the sidebar shows: a session idle or done while
// background tasks still run works all the same; any other status (one that
// waits for the owner, a failed turn) keeps its word.
export function shownStatus(s: Shown): SessionStatus {
  const idle = s.status === "idle" || s.status === "done";
  return idle && (s.backgroundTasks ?? 0) > 0 ? "working" : s.status;
}

// statusKey is the sidebar namespace's word for a status; an unknown one
// (a newer server) reads as idle.
export function statusKey(status: SessionStatus): StatusKey {
  return (statusKeys as Record<string, StatusKey>)[status] ?? "statusIdle";
}

// showsTime: a row shows how long ago its last activity was instead of its
// status word only when nothing is left to say: idle, or done and seen (the
// mock). Seeing a session takes only the bold title away; a failed one keeps
// its word and colour, in whichever section it sits.
export function showsTime(
  s: Pick<SessionSummary, "status" | "unseen">,
): boolean {
  return (
    statusKey(s.status) === "statusIdle" || (s.status === "done" && !s.unseen)
  );
}

// specReady: a spec session whose plan the owner approved. It has nothing
// left to do but be built: where a row would show the time it says so. One
// being built (specBuilt) is no longer waiting for that.
export function specReady(
  s: Pick<SessionSummary, "kind" | "specApprovedAt" | "specContinuedAt">,
  built = false,
): boolean {
  return (
    s.kind === "spec" && !!s.specApprovedAt && !s.specContinuedAt && !built
  );
}

// specBuilt: a spec session that is being built, continued into building in
// itself or with a build started from it (builds: the ids of the spec
// sessions the listed sessions were started from). It is a spec no more:
// no pill, no course line, no Ready.
export function specBuilt(
  s: Pick<SessionSummary, "id" | "kind" | "specContinuedAt">,
  builds: ReadonlySet<string>,
): boolean {
  return s.kind === "spec" && (!!s.specContinuedAt || builds.has(s.id));
}

// specsBuilt is the ids of the spec sessions the given sessions were started
// from (specBuilt's builds).
export function specsBuilt(
  sessions: readonly Pick<SessionSummary, "specId">[],
): Set<string> {
  const out = new Set<string>();
  for (const s of sessions) if (s.specId) out.add(s.specId);
  return out;
}

// statusClass picks the dot color; plan waits on the owner like a question.
export function statusClass(status: SessionStatus): string {
  if (status === "plan") return "st-question";
  if (status === "queued") return "st-working";
  return status in statusKeys ? `st-${status}` : "st-idle";
}
