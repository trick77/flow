import type {
  DeployProjectTarget,
  ErrorCode,
  SessionSummary,
} from "../api/types.gen";

// DeployRunState is a deploy this page follows: started here, or found
// running. version is what it brings, undefined for one found running. failed
// carries the agent's own words (reason) or the code its start was refused
// with. done is seen once the targets were read after it: until then the list
// is older than the deploy.
export type DeployRunState =
  | { phase: "running"; version?: string }
  | { phase: "done"; version?: string; seen?: boolean }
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

// UNASKED is the reason of a target whose run was going when its server
// stopped answering: how the run ended is not known, so nothing is offered.
export const UNASKED = "unasked";

// runsOpen: the agent's latest run for a target is not over.
export function runOpen(t: DeployProjectTarget): boolean {
  const last = t.target.lastDeploy;
  return (
    last !== undefined &&
    last.endedAt === undefined &&
    ["queued", "pulling", "starting"].includes(last.state)
  );
}

// runsWell: the service runs, and its health check, where it has one, says so.
export function runsWell(t: DeployProjectTarget): boolean {
  const { state, health } = t.target;
  return state === "running" && (!health || health === "healthy");
}

// deployTrouble: the service does not run, or says it is unhealthy, whatever is
// released.
export function deployTrouble(
  t: DeployProjectTarget,
): "down" | "unhealthy" | undefined {
  if (t.target.state !== "running") return "down";
  return t.target.health === "unhealthy" ? "unhealthy" : undefined;
}

// DeployView is what a target's line says. What runs decides, not what a run
// reported: a service healthy on the released version is up to date although
// its deploy had given up on it.
export type DeployView =
  | { kind: "deploying"; version?: string }
  | { kind: "deployed"; version?: string }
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
  if (run?.phase === "done" && !run.seen)
    return { kind: "deployed", version: run.version };
  if (run?.phase === "failed" && (t.behind || !runsWell(t)))
    return {
      kind: "failed",
      version: run.version,
      reason: run.reason,
      code: run.code,
    };
  return t.behind
    ? { kind: "behind", lastFailed }
    : {
        kind: "current",
        lastFailed: lastFailed && t.target.health === "healthy",
      };
}

// DEPLOY_TONES are the colours a target can have, the most urgent first. none:
// it runs, and nothing tells whether it is healthy.
export const DEPLOY_TONES = ["err", "sun", "run", "none", "ok"] as const;
export type DeployTone = (typeof DEPLOY_TONES)[number];

export function deployTone(
  t: DeployProjectTarget,
  run: DeployRunState | undefined,
): DeployTone {
  switch (deployView(t, run).kind) {
    case "deploying":
      return "run";
    case "deployed":
      return "ok";
    case "failed":
      return "err";
    case "behind":
      return deployTrouble(t) ? "err" : "sun";
    case "current":
      if (deployTrouble(t)) return "err";
      return t.target.health ? "ok" : "none";
  }
}

// needsOwner: a deploy waits for the owner, runs, or has failed. Not a service
// that is down, nor a release the agent would not deploy: there is nothing to
// click.
export function needsOwner(
  t: DeployProjectTarget,
  run: DeployRunState | undefined,
): boolean {
  const { kind } = deployView(t, run);
  return kind === "behind"
    ? t.target.deployable
    : kind === "deploying" || kind === "failed";
}

// How long after its command a release may be published: a dispatched workflow
// builds first. The clocks of the host and of GitHub may differ a little.
const PUBLISH_MS = 60 * 60_000;
const SKEW_MS = 5 * 60_000;

// madeRelease: the release a target's repository has out is one of the
// session's cycle. The course does not know the version of a dispatched
// workflow's release: that one is told by when it was published, else an old
// session would claim every later release.
export function madeRelease(
  session: Pick<SessionSummary, "course" | "repos">,
  t: DeployProjectTarget,
): boolean {
  const { course, repos } = session;
  const from = t.repo?.toLowerCase();
  if (!course || !from || t.release === undefined) return false;
  const release = plainVersion(t.release);
  const made = course.releases ?? (course.release ? [course.release] : []);
  return made.some((r) => {
    // Without a repository it is the session's first one's (a name, no owner).
    const ofRepo = r.repo
      ? r.repo.toLowerCase() === from
      : repos.length === 0 || from.endsWith(`/${repos[0].toLowerCase()}`);
    if (!ofRepo) return false;
    if (r.version !== undefined) return plainVersion(r.version) === release;
    const after = Date.parse(t.releasedAt ?? "") - Date.parse(r.at);
    return after >= -SKEW_MS && after <= PUBLISH_MS;
  });
}

// releasedBy: the session made the release a target is behind on, and has not
// deployed it.
export function releasedBy(
  session: Pick<SessionSummary, "course" | "repos">,
  t: DeployProjectTarget,
): boolean {
  return (
    t.behind &&
    session.course?.deploy?.state !== "done" &&
    madeRelease(session, t)
  );
}
