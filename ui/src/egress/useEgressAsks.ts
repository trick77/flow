import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { listEgressAsks } from "../api";
import type { AppEvent, EgressAsk } from "../api/types.gen";
import { RETRY_BASE_MS, type StreamFollower } from "../sidebar/useSessions";

interface EgressAsks {
  // asks are the open questions, oldest first.
  asks: EgressAsk[];
  // drop takes a question away at once (its answer was taken) and reads the
  // rest again.
  drop: (id: string) => void;
  // described counts the egress.described frames and the stream's reopens:
  // hosts got descriptions, whoever shows egress lists reads them again when
  // it changes.
  described: number;
  // follower goes to useSessions: the app stream's frames and (re)opens.
  follower: StreamFollower;
}

const byAskedAt = (a: EgressAsk, b: EgressAsk) =>
  a.askedAt < b.askedAt ? -1 : a.askedAt > b.askedAt ? 1 : 0;

// applyAskEvent is the list after one app event: egress.asked adds its
// question (once), egress.settled takes it away; others change nothing.
function applyAskEvent(list: EgressAsk[], e: AppEvent): EgressAsk[] {
  if (e.kind === "egress.asked" && e.egressAsk) {
    const ask = e.egressAsk;
    if (list.some((a) => a.id === ask.id)) return list;
    return [...list, ask].sort(byAskedAt);
  }
  if (e.kind === "egress.settled" && e.egressAskId) {
    const id = e.egressAskId;
    return list.some((a) => a.id === id)
      ? list.filter((a) => a.id !== id)
      : list;
  }
  return list;
}

// useEgressAsks keeps the open network questions: read on mount and on every
// (re)open of /api/events (it has no replay), on egress.described and when a
// suggested pattern may have changed, changed by egress.asked and
// egress.settled in between. Frames that arrive while a read is under way are
// applied again on top of its answer; only the newest read counts. A failed
// read keeps what is shown and is tried again (useRetry).
export function useEgressAsks(): EgressAsks {
  const [asks, setAsks] = useState<EgressAsk[]>([]);
  const [described, setDescribed] = useState(0);
  const generation = useRef(0);
  const during = useRef<AppEvent[] | null>(null);

  const retry = useRetry();

  const reload = useCallback(
    function load() {
      const gen = ++generation.current;
      during.current = [];
      retry.started();
      listEgressAsks().then(
        (list) => {
          if (gen !== generation.current) return;
          retry.loaded();
          const frames = during.current ?? [];
          during.current = null;
          setAsks(frames.reduce(applyAskEvent, [...list].sort(byAskedAt)));
        },
        () => {
          if (gen !== generation.current) return;
          during.current = null;
          retry.failed(load);
        },
      );
    },
    [retry],
  );

  useEffect(() => {
    reload();
  }, [reload]);

  // patterned: a question shown offers a pattern.
  const patterned = useRef(false);
  useEffect(() => {
    patterned.current = asks.some((a) => a.pattern);
  }, [asks]);

  // An answer can change the others' suggested pattern (a rule now shares
  // it, or the pattern decided them): read them again.
  const drop = useCallback(
    (id: string) => {
      setAsks((list) => list.filter((a) => a.id !== id));
      reload();
    },
    [reload],
  );

  // opened: the stream opened before. A reopen may have missed
  // egress.described frames, so it counts as one; the first open does not
  // (the lists were just read on mount).
  const opened = useRef(false);

  const follower = useMemo<StreamFollower>(
    () => ({
      onEvent: (e) => {
        if (e.kind === "egress.described") {
          setDescribed((n) => n + 1);
          reload();
          return;
        }
        if (e.kind !== "egress.asked" && e.kind !== "egress.settled") return;
        during.current?.push(e);
        setAsks((list) => applyAskEvent(list, e));
        // A pattern is read anew each time: a question with one has a
        // sibling, the others shown may now get it; a question closing can
        // take it from the rest.
        if (
          e.kind === "egress.asked" ? e.egressAsk?.pattern : patterned.current
        )
          reload();
      },
      onOpen: () => {
        if (opened.current) setDescribed((n) => n + 1);
        opened.current = true;
        reload();
      },
    }),
    [reload],
  );

  return { asks, drop, described, follower };
}

const RETRY_MAX_MS = 30_000;

interface Retry {
  // started: a load goes out, a pending retry is no longer needed.
  started: () => void;
  // loaded: the list is current, the next failure waits from the start again.
  loaded: () => void;
  // failed: load runs again after the wait, which doubles per failure.
  failed: (load: () => unknown) => void;
}

// useRetry tries a follower's failed load again: the stream reopens only
// after a drop, a list that failed on an open stream would stay old. Nothing
// runs once unmounted. What it returns never changes.
export function useRetry(): Retry {
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const wait = useRef(RETRY_BASE_MS);
  const live = useRef(false);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      clearTimeout(timer.current);
    };
  }, []);
  return useMemo(
    () => ({
      started: () => clearTimeout(timer.current),
      loaded: () => {
        wait.current = RETRY_BASE_MS;
      },
      failed: (load) => {
        if (!live.current) return;
        timer.current = setTimeout(load, wait.current);
        wait.current = Math.min(wait.current * 2, RETRY_MAX_MS);
      },
    }),
    [],
  );
}

// joinFollowers hands each frame and (re)open to every follower in turn.
export function joinFollowers(...fs: StreamFollower[]): StreamFollower {
  return {
    onEvent: (e) => fs.forEach((f) => f.onEvent(e)),
    onOpen: () => fs.forEach((f) => f.onOpen()),
  };
}
