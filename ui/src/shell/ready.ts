import type { ReadState } from "./lastRead";

// A source still unanswered this long after the view's mount counts as failed:
// its answer shows late, as a live event would.
export const LATE_MS = 2000;
// The view shows what it has after this, whatever stands out.
export const CAP_MS = 5000;

// ReadyInput is what a session's view waits for before it shows. A source the
// view does not read is left out: it would stay "reading" for good.
export interface ReadyInput {
  // The sandbox does not run: nothing comes.
  down: boolean;
  kind: "standard" | "orchestrator" | "spec" | "child";
  log: {
    // The whole log is read back, or came to rest without its stream saying
    // so (Timeline's onRested), or the start's echo stands in for it.
    ended: boolean;
    // The preview of a long log's end shows.
    previewing: boolean;
  };
  // A spec: whether its plan or the conversation shows is known.
  decided?: boolean;
  usage?: ReadState;
  deploys?: ReadState;
  detail?: ReadState;
  previews?: ReadState;
  late: boolean;
  capped: boolean;
}

// viewReady says whether a session's view is complete: nothing that is still
// on its way would move what it shows.
export function viewReady(v: ReadyInput): boolean {
  if (v.down || v.capped) return true;
  // The swap of the preview for the whole log keeps the timeline's end; an
  // orchestrator's page would get its subagent rows with it.
  const logged = v.log.ended || (v.log.previewing && v.kind !== "orchestrator");
  if (!logged || (v.kind === "spec" && !v.decided)) return false;
  return (
    v.late ||
    [v.usage, v.deploys, v.detail, v.previews].every((s) => s !== "reading")
  );
}
