import type { Course, DeployProjectTarget, ErrorCode } from "../api/types.gen";

// DeployRunState is a deploy this page follows: started here, or found
// running. version is what it brings, undefined for one found running. failed
// carries the agent's own words (reason) or the code its start was refused
// with.
export type DeployRunState =
  | { phase: "running"; version?: string }
  | { phase: "done"; version?: string }
  | { phase: "failed"; version?: string; reason?: string; code?: ErrorCode };

export function deployKey(t: DeployProjectTarget): string {
  return [t.projectId, t.server.id, t.target.project, t.target.service].join(
    "\n",
  );
}

// plainVersion is a version or a tag without its leading v: the image's label
// and the release's tag then read alike.
export function plainVersion(v: string): string {
  return /^v\d/.test(v) ? v.slice(1) : v;
}

// runsOpen: the agent's latest run for a target is not over.
export function runOpen(t: DeployProjectTarget): boolean {
  const last = t.target.lastDeploy;
  return (
    last !== undefined &&
    last.endedAt === undefined &&
    ["queued", "pulling", "starting"].includes(last.state)
  );
}

// DeployView is what a target's line says. What runs decides, not what a run
// reported: a service healthy on the released version is up to date although
// its deploy had given up on it.
export type DeployView =
  | { kind: "deploying"; version?: string }
  | { kind: "failed"; version?: string; reason?: string; code?: ErrorCode }
  | { kind: "behind"; lastFailed: boolean }
  | { kind: "current"; lastFailed: boolean };

export function deployView(
  t: DeployProjectTarget,
  run: DeployRunState | undefined,
): DeployView {
  if (run?.phase === "running")
    return { kind: "deploying", version: run.version };
  const lastFailed = t.target.lastDeploy?.state === "failed";
  const well = t.target.state === "running" && t.target.health === "healthy";
  if (run?.phase === "failed" && (t.behind || !well))
    return {
      kind: "failed",
      version: run.version,
      reason: run.reason,
      code: run.code,
    };
  return t.behind
    ? { kind: "behind", lastFailed }
    : { kind: "current", lastFailed: lastFailed && well };
}

// releasedBy: a session's cycle made the release a target is behind on, and
// has not deployed it. A release whose version the course does not know
// counts: the cycle has one out, and which is all it cannot say.
export function releasedBy(
  course: Course | undefined,
  t: DeployProjectTarget,
): boolean {
  if (!course || !t.behind || course.deploy?.state === "done") return false;
  const made = course.releases ?? (course.release ? [course.release] : []);
  return made.some(
    (r) =>
      r.version === undefined ||
      plainVersion(r.version) === plainVersion(t.release ?? ""),
  );
}
