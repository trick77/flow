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
import {
  deployKey,
  runOpen,
  runsWell,
  UNASKED,
  type DeployRunState,
} from "./model";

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
// ask: a service does not vanish because its server was slow once. A run that
// was going is not kept: it ends unseen, and would show as going for as long
// as the server stays away. It may still go, so its target offers no deploy
// until the server answers.
function merged(
  was: DeployTargets | null | undefined,
  list: DeployTargets,
): DeployTargets {
  if (!was || list.failed.length === 0) return list;
  const down = new Set(list.failed.map((f) => f.server.id));
  const kept = was.targets
    .filter((t) => down.has(t.server.id))
    .map((t) =>
      runOpen(t)
        ? {
            ...t,
            target: {
              ...t.target,
              lastDeploy: undefined,
              deployable: false,
              reason: UNASKED,
            },
          }
        : t,
    );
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

// forgetTargets: a deploy starts, what was read before it no longer holds. A
// view opened next waits for its own read rather than offer the deploy again.
function forgetTargets(projectId: string): void {
  targetReads.forget(projectId);
  targetReads.forget("");
}

// openRuns is the runs remembered targets were in: they show as going, and
// offer no deploy, until a read tells how they stand.
function openRuns(list: DeployTargets | null): Record<string, DeployRunState> {
  const runs: Record<string, DeployRunState> = {};
  for (const t of list?.targets ?? [])
    if (runOpen(t)) runs[deployKey(t)] = { phase: "running" };
  return runs;
}

// afterRead is the runs once their targets were read: an ended one is seen, a
// failed one whose service runs the release after all is over, so is one going
// that nobody follows (openRuns), also where the server could not be asked:
// nothing would ever end it.
function afterRead(
  runs: Record<string, DeployRunState>,
  list: DeployTargets,
  followed: ReadonlySet<string>,
): Record<string, DeployRunState> {
  const next = { ...runs };
  for (const [key, run] of Object.entries(runs))
    if (run.phase === "running" && !followed.has(key)) delete next[key];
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
  // own: this view has read the list itself, listed is not just remembered.
  own: boolean;
  failed: boolean;
  runs: Readonly<Record<string, DeployRunState>>;
  start: (t: DeployProjectTarget) => void;
}

// useDeploys reads what runs on the deploy servers beside what is released,
// of one project or of all, starts a deploy on the owner's click and follows
// it. A run found going (started before the page opened) is followed too. The
// server keeps nothing of it: the deploy agent tells.
// Remembered targets may be older than a deploy made elsewhere: a click on one
// shows as going at once, but starts it only once this view's own read still
// says the same.
// Not enabled it tells nothing, not even what is remembered: another session
// of the project may have read that, and no read here would ever correct it.
export function useDeploys(projectId?: string, enabled = true): Deploys {
  const listKey = projectId ?? "";
  const [listed, setListed] = useState<DeployTargets | null>(
    () => targetReads.get(listKey) ?? null,
  );
  const [failed, setFailed] = useState(false);
  const [runs, setRuns] = useState<Record<string, DeployRunState>>(() =>
    openRuns(listed),
  );
  // One read ahead may answer after the mount, before this view's own read.
  const read = useReadState(targetReads, listKey);
  if (listed === null && read === "answered") {
    const held = targetReads.get(listKey);
    if (held) {
      setListed(held);
      setRuns(openRuns(held));
    }
  }
  const [rev, setRev] = useState(0);
  const alive = useRef(false);
  // The targets with a run followed, so a second click or read adds none.
  const following = useRef(new Set<string>());
  // The list this view has read itself, and the targets clicked before that.
  const own = useRef<string | undefined>(undefined);
  // own for the render.
  const [ownKey, setOwnKey] = useState<string>();
  const asked = useRef(new Map<string, DeployProjectTarget>());

  useEffect(() => {
    alive.current = true;
    const held = following.current;
    const waiting = asked.current;
    return () => {
      alive.current = false;
      held.clear();
      waiting.clear();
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

  // send starts the deploy of a target already marked as followed.
  const send = useCallback(
    (t: DeployProjectTarget, version: string) => {
      const key = deployKey(t);
      forgetTargets(t.projectId);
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
            // Read while the start was on its way: older than the run.
            forgetTargets(t.projectId);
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
    [end, follow],
  );

  const start = useCallback(
    (t: DeployProjectTarget) => {
      const key = deployKey(t);
      const version = t.release;
      if (version === undefined || following.current.has(key)) return;
      following.current.add(key);
      put(key, { phase: "running", version });
      if (own.current === listKey) {
        send(t, version);
        return;
      }
      asked.current.set(key, t);
      // The read it waits for failed: not another minute.
      if (failed) setRev((n) => n + 1);
    },
    [put, send, listKey, failed],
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
        own.current = listKey;
        setOwnKey(listKey);
        for (const [key, was] of asked.current) {
          const t = list.targets.find((x) => deployKey(x) === key);
          // One its server says nothing of is tried: the start tells why not.
          if (!t || (t.behind && t.release === was.release && !runOpen(t)))
            send(was, was.release!);
          else following.current.delete(key);
        }
        asked.current.clear();
        const followed = new Set(following.current);
        setRuns((all) => afterRead(all, list, followed));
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
      (err: unknown) => {
        if (!current) return;
        if (known()) targetReads.fail(listKey);
        setFailed(true);
        for (const [key, t] of asked.current) {
          following.current.delete(key);
          put(key, {
            phase: "failed",
            version: t.release,
            code: errorCode(err),
          });
        }
        asked.current.clear();
        next();
      },
    );
    return () => {
      current = false;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", again);
    };
  }, [projectId, listKey, enabled, rev, anyFailed, follow, put, send]);

  const isOwn = ownKey === listKey;
  return useMemo(
    () =>
      enabled
        ? { listed, own: isOwn, failed, runs, start }
        : { listed: null, own: false, failed: false, runs: {}, start },
    [enabled, listed, isOwn, failed, runs, start],
  );
}
