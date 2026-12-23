import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  answerLost,
  errorCode,
  getDeployRun,
  listDeployTargets,
  startDeploy,
} from "../api";
import type { DeployProjectTarget, DeployTargets } from "../api/types.gen";
import { lastRead, useReadState, type ReadState } from "../shell/lastRead";
import { deployKey, runOpen, runsWell, type DeployRunState } from "./model";

// How often the targets are read again: they change without an event. After a
// failed deploy sooner, a service often gets healthy after its deploy gave up.
export const REREAD_MS = 60_000;
export const REREAD_FAILED_MS = 15_000;
export const POLL_MS = 2_000;
// How long a run is followed while no answer tells of it (Flow restarting on
// its own deploy takes under a minute), and how often a start whose answer
// was lost is sent again.
export const GIVE_UP_MS = 10 * 60_000;
export const START_TRIES = 5;

// merged is a new answer with what was last known of the servers it could not
// ask: a service does not vanish because its server was slow once.
function merged(
  was: DeployTargets | null | undefined,
  list: DeployTargets,
): DeployTargets {
  if (!was || list.failed.length === 0) return list;
  const down = new Set(list.failed.map((f) => f.server.id));
  const kept = was.targets.filter((t) => down.has(t.server.id));
  return { ...list, targets: [...list.targets, ...kept] };
}

// The last targets per project, "" those of all.
const targetReads = lastRead<DeployTargets>();

// warmDeploys reads the targets ahead of the view that shows them.
export function warmDeploys(projectId?: string): void {
  const key = projectId ?? "";
  targetReads.once(key, async () => {
    const list = await listDeployTargets(projectId);
    return merged(targetReads.get(key), list);
  });
}

export function useDeploysReadState(projectId?: string): ReadState {
  return useReadState(targetReads, projectId ?? "");
}

// afterRead is the runs once their targets were read: an ended one is seen, a
// failed one whose service runs the release after all is over.
function afterRead(
  runs: Record<string, DeployRunState>,
  list: DeployTargets,
): Record<string, DeployRunState> {
  const next = { ...runs };
  for (const t of list.targets) {
    const key = deployKey(t);
    const run = next[key];
    if (
      (run?.phase === "done" && !run.seen) ||
      (run?.phase === "failed" && !t.behind && runsWell(t))
    )
      next[key] = { phase: "done", version: run.version, seen: true };
  }
  return next;
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

export interface Deploys {
  // null until read, by this view or an earlier one; a failed read keeps what
  // was read before, of one server (listed.failed) as of all.
  listed: DeployTargets | null;
  failed: boolean;
  runs: Readonly<Record<string, DeployRunState>>;
  start: (t: DeployProjectTarget) => void;
}

// useDeploys reads what runs on the deploy servers beside what is released,
// of one project or of all, starts a deploy on the owner's click and follows
// it. A run found going (started before the page opened) is followed too. The
// server keeps nothing of it: the deploy agent tells.
export function useDeploys(projectId?: string, enabled = true): Deploys {
  const listKey = projectId ?? "";
  const [listed, setListed] = useState<DeployTargets | null>(
    () => targetReads.get(listKey) ?? null,
  );
  // One read ahead may answer after the mount, before this view's own read.
  const read = useReadState(targetReads, listKey);
  if (listed === null && read === "answered") {
    const held = targetReads.get(listKey);
    if (held) setListed(held);
  }
  const [failed, setFailed] = useState(false);
  const [runs, setRuns] = useState<Record<string, DeployRunState>>({});
  const [rev, setRev] = useState(0);
  const alive = useRef(false);
  // The targets with a run followed, so a second click or read adds none.
  const following = useRef(new Set<string>());

  useEffect(() => {
    alive.current = true;
    const held = following.current;
    return () => {
      alive.current = false;
      held.clear();
    };
  }, []);

  const put = useCallback((key: string, run: DeployRunState | undefined) => {
    setRuns((all) => {
      const next = { ...all };
      if (run) next[key] = run;
      else delete next[key];
      return next;
    });
  }, []);

  // end stops following a target's run and reads what runs now.
  const end = useCallback(
    (key: string, run: DeployRunState | undefined) => {
      following.current.delete(key);
      put(key, run);
      setRev((n) => n + 1);
    },
    [put],
  );

  const follow = useCallback(
    async (key: string, serverId: string, runId: string, version?: string) => {
      let heard = Date.now();
      while (Date.now() - heard < GIVE_UP_MS) {
        await sleep(POLL_MS);
        if (!alive.current) return;
        try {
          const run = await getDeployRun(serverId, runId);
          if (!alive.current) return;
          heard = Date.now();
          if (!run.ended) continue;
          end(
            key,
            run.state === "done"
              ? { phase: "done", version }
              : { phase: "failed", version, reason: run.error },
          );
          return;
        } catch (err) {
          if (!alive.current) return;
          // Flow restarts, or the agent does: the run goes on without them.
          if (!answerLost(err)) break;
        }
      }
      end(key, undefined);
    },
    [end],
  );

  const start = useCallback(
    (t: DeployProjectTarget) => {
      const key = deployKey(t);
      const version = t.release;
      if (version === undefined || following.current.has(key)) return;
      following.current.add(key);
      put(key, { phase: "running", version });
      // One id for every try: the agent starts one run for it.
      const body = {
        serverId: t.server.id,
        project: t.target.project,
        service: t.target.service,
        version,
        requestId: crypto.randomUUID(),
      };
      void (async () => {
        for (let n = 1; ; n++) {
          try {
            const run = await startDeploy(t.projectId, body);
            if (alive.current) await follow(key, t.server.id, run.id, version);
            return;
          } catch (err) {
            if (!alive.current) return;
            if (!answerLost(err) || n >= START_TRIES) {
              end(key, { phase: "failed", version, code: errorCode(err) });
              return;
            }
            await sleep(POLL_MS);
            if (!alive.current) return;
          }
        }
      })();
    },
    [end, follow, put],
  );

  const anyFailed = Object.values(runs).some((r) => r.phase === "failed");
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const again = () => setRev((n) => n + 1);
    // A page nobody looks at asks nothing; it reads once it is seen again.
    const due = () => {
      if (!document.hidden) again();
      else document.addEventListener("visibilitychange", again, { once: true });
    };
    const next = () => {
      timer = setTimeout(due, anyFailed ? REREAD_FAILED_MS : REREAD_MS);
    };
    const known = targetReads.ticket(listKey);
    listDeployTargets(projectId).then(
      (list) => {
        if (!current) return;
        setFailed(false);
        // Over the project's own last targets, not those in state, which are
        // another project's right after a switch.
        const now = merged(targetReads.get(listKey), list);
        setListed(known() ? targetReads.put(listKey, now) : now);
        setRuns((all) => afterRead(all, list));
        for (const t of list.targets) {
          const key = deployKey(t);
          const last = t.target.lastDeploy;
          if (!last || !runOpen(t) || following.current.has(key)) continue;
          following.current.add(key);
          put(key, { phase: "running" });
          void follow(key, t.server.id, last.id);
        }
        next();
      },
      () => {
        if (!current) return;
        if (known()) targetReads.fail(listKey);
        setFailed(true);
        next();
      },
    );
    return () => {
      current = false;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", again);
    };
  }, [projectId, listKey, enabled, rev, anyFailed, follow, put]);

  return useMemo(
    () => ({ listed, failed, runs, start }),
    [listed, failed, runs, start],
  );
}
