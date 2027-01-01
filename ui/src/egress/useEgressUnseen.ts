import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { getEgressUnseen } from "../api";
import type { StreamFollower } from "../sidebar/useSessions";
import { useRetry } from "./useEgressAsks";

interface UnseenHosts {
  // count is the unapproved hosts newer than the seen mark.
  count: number;
  // follower goes to useSessions: the app stream's frames and (re)opens.
  follower: StreamFollower;
}

// useEgressUnseen keeps the count of unapproved hosts not seen yet: read on
// mount and on every (re)open of /api/events (it has no replay), set by
// egress.unseen in between (no field means 0). A frame that arrives while a
// read is under way wins over its answer; only the newest read counts. A
// failed read keeps what is shown and is tried again (useRetry).
export function useEgressUnseen(): UnseenHosts {
  const [count, setCount] = useState(0);
  const generation = useRef(0);

  const retry = useRetry();

  const reload = useCallback(
    function load() {
      const gen = ++generation.current;
      retry.started();
      getEgressUnseen().then(
        (u) => {
          if (gen !== generation.current) return;
          retry.loaded();
          setCount(u.count);
        },
        () => {
          if (gen === generation.current) retry.failed(load);
        },
      );
    },
    [retry],
  );

  useEffect(() => {
    reload();
  }, [reload]);

  const follower = useMemo<StreamFollower>(
    () => ({
      onEvent: (e) => {
        if (e.kind !== "egress.unseen") return;
        // Newer than any read under way: its answer no longer counts.
        generation.current++;
        setCount(e.egressUnseen ?? 0);
      },
      onOpen: reload,
    }),
    [reload],
  );

  return { count, follower };
}
