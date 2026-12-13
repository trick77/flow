import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { listEgressAsks } from "../api";
import type { AppEvent, EgressAsk } from "../api/types.gen";
import type { StreamFollower } from "../sidebar/useSessions";

export interface EgressAsks {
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
export function applyAskEvent(list: EgressAsk[], e: AppEvent): EgressAsk[] {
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
// read keeps what is shown.
export function useEgressAsks(): EgressAsks {
  const [asks, setAsks] = useState<EgressAsk[]>([]);
  const [described, setDescribed] = useState(0);
  const generation = useRef(0);
  const during = useRef<AppEvent[] | null>(null);

  const reload = useCallback(() => {
    const gen = ++generation.current;
    during.current = [];
    listEgressAsks().then(
      (list) => {
        if (gen !== generation.current) return;
        const frames = during.current ?? [];
        during.current = null;
        setAsks(frames.reduce(applyAskEvent, [...list].sort(byAskedAt)));
      },
      () => {
        if (gen === generation.current) during.current = null;
      },
    );
  }, []);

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

// joinFollowers hands each frame and (re)open to every follower in turn.
export function joinFollowers(...fs: StreamFollower[]): StreamFollower {
  return {
    onEvent: (e) => fs.forEach((f) => f.onEvent(e)),
    onOpen: () => fs.forEach((f) => f.onOpen()),
  };
}
