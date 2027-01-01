import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { errorCode, listSchedules } from "../api";
import type { AppEvent, ErrorCode, Schedule } from "../api/types.gen";
import { useRetry } from "../egress/useEgressAsks";
import type { StreamFollower } from "../sidebar/useSessions";

// applyScheduleEvent changes the list by one /api/events frame; other kinds
// leave it as it is. A new schedule goes to the end, as the server lists
// them (oldest first).
export function applyScheduleEvent(list: Schedule[], e: AppEvent): Schedule[] {
  switch (e.kind) {
    case "schedule.updated": {
      const s = e.schedule;
      if (!s) return list;
      return list.some((x) => x.id === s.id)
        ? list.map((x) => (x.id === s.id ? s : x))
        : [...list, s];
    }
    case "schedule.removed":
      return list.filter((x) => x.id !== e.scheduleId);
    default:
      return list;
  }
}

// applyScheduleAnswer changes the list by the answer of the owner's own
// request (a schedule as answered, or a removal). An answer is no event: one
// that comes back after the stream has shown a newer state must not set it
// back. So an older answer is dropped (the server moves updatedAt with
// everything it changes of the schedule itself: a disable, a claimed slot's
// nextRunAt), and what the runs change (running, lastRun, unacknowledged)
// stays the stream's.
export function applyScheduleAnswer(list: Schedule[], e: AppEvent): Schedule[] {
  const answer = e.schedule;
  if (e.kind !== "schedule.updated" || !answer) {
    return applyScheduleEvent(list, e);
  }
  const known = list.find((x) => x.id === answer.id);
  if (!known) return applyScheduleEvent(list, e);
  if (Date.parse(answer.updatedAt) < Date.parse(known.updatedAt)) return list;
  const merged: Schedule = {
    ...answer,
    running: known.running,
    lastRun: known.lastRun,
    unacknowledged: known.unacknowledged,
  };
  return list.map((x) => (x.id === merged.id ? merged : x));
}

export interface SchedulesState {
  schedules: Schedule[];
  // The first load has answered (with a list or an error).
  loaded: boolean;
  error: ErrorCode | null;
  // apply takes the answer of the owner's own request at once
  // (applyScheduleAnswer).
  apply: (e: AppEvent) => void;
  reload: () => Promise<void>;
  // follower goes to useSessions: the app stream's frames and (re)opens.
  follower: StreamFollower;
}

type Change = { e: AppEvent; answer: boolean };

const replay = (list: Schedule[], c: Change) =>
  c.answer ? applyScheduleAnswer(list, c.e) : applyScheduleEvent(list, c.e);

// useSchedules keeps the schedules: loaded on mount and on every (re)open of
// /api/events (it has no replay), changed by its schedule.updated and
// schedule.removed frames in between. Changes that arrive while a load is
// under way are applied again on top of its answer; only the newest of
// overlapping loads counts. A failed load's error stands until a load
// succeeds (useRetry, or reload: the pages' Retry) or, once a list was read,
// the stream brings a schedule's change. The stream is useSessions's:
// follower hears it.
export function useSchedules(): SchedulesState {
  const [schedules, setSchedules] = useState<Schedule[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const generation = useRef(0);
  // A load has succeeded: there is a list the stream's changes go on top of.
  const read = useRef(false);
  // Changes since the newest load started; null while no load is under way.
  const during = useRef<Change[] | null>(null);
  // The schedules removed since the page loaded: an answer that comes after
  // the removal (an edit's, a creation's) must not list one again.
  const gone = useRef(new Set<string>());

  const retry = useRetry();

  const reload = useCallback(
    function load(): Promise<void> {
      const gen = ++generation.current;
      during.current = [];
      retry.started();
      return listSchedules().then(
        (list) => {
          if (gen !== generation.current) return;
          retry.loaded();
          read.current = true;
          const changes = during.current ?? [];
          during.current = null;
          setSchedules(changes.reduce(replay, list.items));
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

  const change = useCallback((c: Change) => {
    if (c.e.kind !== "schedule.updated" && c.e.kind !== "schedule.removed") {
      return;
    }
    const id = c.e.scheduleId ?? "";
    if (c.e.kind === "schedule.removed") gone.current.add(id);
    else if (c.answer && gone.current.has(id)) return;
    during.current?.push(c);
    setSchedules((prev) => replay(prev, c));
    // The stream brings schedules again: a later load that failed is no
    // reason to hide the list. One never read would pass for whole.
    if (!c.answer && read.current) setError(null);
  }, []);
  const apply = useCallback(
    (e: AppEvent) => change({ e, answer: true }),
    [change],
  );
  const follower = useMemo<StreamFollower>(
    () => ({
      onEvent: (e) => change({ e, answer: false }),
      onOpen: () => void reload(),
    }),
    [change, reload],
  );

  return { schedules, loaded, error, apply, reload, follower };
}
