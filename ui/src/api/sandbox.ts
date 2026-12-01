import type { Sandbox, SandboxState } from "./types.gen";

// The sandbox's state as the controls read it, one rule for the project
// card, the header chip, the session's notice and the review panel.
type SandboxLike = Pick<Sandbox, "state" | "busy">;

// sandboxBusy: an operation runs on the sandbox now (setup, start, stop,
// rebuild, delete); another one would wait or be refused with sandbox_busy.
export function sandboxBusy(sb?: Pick<Sandbox, "busy">): boolean {
  return sb?.busy === true;
}

// sandboxStale: setup or stopping with nothing running: the operation did
// not finish (Flow restarted mid-way, the host went down).
export function sandboxStale(sb?: SandboxLike): boolean {
  return (
    sb !== undefined &&
    !sandboxBusy(sb) &&
    (sb.state === "setup" || sb.state === "stopping")
  );
}

// sandboxStartable: a start helps now: nothing runs and the sandbox is not
// warm, nor being deleted. Without a sandbox known a start is offered.
export function sandboxStartable(sb?: SandboxLike): boolean {
  if (sb === undefined) return true;
  if (sandboxBusy(sb)) return false;
  const s: SandboxState = sb.state;
  return s !== "warm" && s !== "deleting";
}

// The colour of a sandbox's dot: running, in progress, failed, or not
// running.
export type SandboxDot = "warm" | "busy" | "failed" | "down";

// sandboxDot is the one colour rule for the sidebar's project dot and the
// header chip, as the project card says it: in progress while an operation
// runs (busy); a setup or stop with nothing running did not finish and reads
// as failed.
export function sandboxDot(sandbox: SandboxLike): SandboxDot {
  if (sandboxBusy(sandbox)) return "busy";
  if (sandboxStale(sandbox)) return "failed";
  switch (sandbox.state) {
    case "warm":
      return "warm";
    case "deleting":
      return "busy";
    case "failed":
      return "failed";
    default:
      return "down";
  }
}
