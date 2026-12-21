import type { SessionStatus, SessionSummary } from "../api/types.gen";

// RowState is a status as a row shows it: a session's, or waits: its steered
// course waits on the owner while no turn runs, or its last reply asks them
// (rowStatus), which no session status carries.
export type RowState = SessionStatus | "waits";

const statusKeys = {
  approval: "statusApproval",
  question: "statusQuestion",
  plan: "statusPlan",
  working: "statusWorking",
  queued: "statusQueued",
  done: "statusDone",
  failed: "statusFailed",
  idle: "statusIdle",
  waits: "statusWaits",
} as const satisfies Record<RowState, string>;

export type StatusKey = (typeof statusKeys)[RowState];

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
export function statusKey(status: RowState): StatusKey {
  return (statusKeys as Record<string, StatusKey>)[status] ?? "statusIdle";
}

// showsTime: a row shows how long ago its last activity was instead of its
// status word only when nothing is left to say: idle, or done and seen (the
// mock). Seeing a session takes only the bold title away; a failed one keeps
// its word and colour, in whichever section it sits.
export function showsTime(s: { status: RowState; unseen: boolean }): boolean {
  return (
    statusKey(s.status) === "statusIdle" || (s.status === "done" && !s.unseen)
  );
}

// statusClass picks the dot color. One colour says "your turn": an approval,
// a question, a plan and a course's wait share it.
export function statusClass(status: RowState): string {
  if (status === "queued") return "st-working";
  if (status === "question" || status === "plan" || status === "waits") {
    return "st-approval";
  }
  return status in statusKeys ? `st-${status}` : "st-idle";
}
