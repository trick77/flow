import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { errorCode, listSignals } from "../api";
import type { AppEvent, ErrorCode, Signal } from "../api/types.gen";
import { useRetry } from "../egress/useEgressAsks";
import type { StreamFollower } from "../sidebar/useSessions";
import { byNewest } from "./parts";

// applySignalEvent changes the list by one /api/events frame; other kinds
// leave it as it is. A signal not known yet goes into its place by its time,
// as the list is read (newest first).
export function applySignalEvent(list: Signal[], e: AppEvent): Signal[] {
  switch (e.kind) {
    case "signal.updated": {
      const s = e.signal;
      if (!s) return list;
      return list.some((x) => x.id === s.id)
        ? list.map((x) => (x.id === s.id ? s : x))
        : [...list, s].sort(byNewest);
    }
    case "signal.removed":
      return list.filter((x) => x.id !== e.signalId);
    default:
      return list;
  }
}

export interface SignalsState {
  signals: Signal[];
  // The first load has answered (with a list or an error).
  loaded: boolean;
  error: ErrorCode | null;
  // apply takes an event of the app stream at once (applySignalEvent).
  apply: (e: AppEvent) => void;
  reload: () => Promise<void>;
  // follower goes to useSessions: the app stream's frames and (re)opens.
  follower: StreamFollower;
}

// useSignals keeps the signals: loaded on mount and on every (re)open of
// /api/events (it has no replay), changed by its signal.updated and
// signal.removed frames in between. Changes that arrive while a load is
// under way are applied again on top of its answer; only the newest of
// overlapping loads counts. A failed load's error stands until a load
// succeeds (useRetry, or reload: the pages' Retry) or, once a list was read,
// the stream brings a signal's change. The stream is useSessions's: follower
// hears it.
export function useSignals(): SignalsState {
  const [signals, setSignals] = useState<Signal[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const generation = useRef(0);
  // A load has succeeded: there is a list the stream's changes go on top of.
  const read = useRef(false);
  // Changes since the newest load started; null while no load is under way.
  const during = useRef<AppEvent[] | null>(null);

  const retry = useRetry();

  const reload = useCallback(
    function load(): Promise<void> {
      const gen = ++generation.current;
      during.current = [];
      retry.started();
      return listSignals("all").then(
        (list) => {
          if (gen !== generation.current) return;
          retry.loaded();
          read.current = true;
          const events = during.current ?? [];
          during.current = null;
          setSignals(
            events.reduce(applySignalEvent, [...list.items].sort(byNewest)),
          );
          setError(null);
          setLoaded(true);
        },
        (err: unknown) => {
          if (gen !== generation.current) return;
          during.current = null;
          setError(errorCode(err));
          setLoaded(true);
          retry.failed(load);
        },
      );
    },
    [retry],
  );

  useEffect(() => {
    void reload();
  }, [reload]);

  const apply = useCallback((e: AppEvent) => {
    if (e.kind !== "signal.updated" && e.kind !== "signal.removed") {
      return;
    }
    during.current?.push(e);
    setSignals((prev) => applySignalEvent(prev, e));
    // The stream brings signals again: a later load that failed is no reason
    // to hide the list. One never read would pass for whole.
    if (read.current) setError(null);
  }, []);
  const follower = useMemo<StreamFollower>(
    () => ({
      onEvent: apply,
      onOpen: () => void reload(),
    }),
    [apply, reload],
  );

  return { signals, loaded, error, apply, reload, follower };
}
