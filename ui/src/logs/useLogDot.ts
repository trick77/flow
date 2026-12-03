import { useCallback, useEffect, useState } from "react";

import { listLogs } from "../api";
import { readStored, writeStored } from "../shell/storage";

// SEEN_KEY holds the id of the newest warn or error record the owner has
// seen on the log page, in this browser.
export const SEEN_KEY = "flow.logs.seen";

function readSeen(): number {
  const n = Number(readStored(SEEN_KEY));
  return Number.isFinite(n) && n > 0 ? n : 0;
}

// useLogDot says whether a warn or error record exists that the owner has not
// seen: the newest one at mount (read once) or one the stream announced since
// (logAlertId). markSeen(id) records that the owner has seen up to id.
export function useLogDot(logAlertId: number): {
  unseen: boolean;
  markSeen: (id: number) => void;
} {
  const [fetched, setFetched] = useState(0);
  const [seen, setSeen] = useState(readSeen);

  useEffect(() => {
    let live = true;
    listLogs({ level: "warn", limit: 1 }).then(
      (page) => {
        if (live) setFetched(page.records[0]?.id ?? 0);
      },
      () => {
        // No dot without an answer: the page shows the failure.
      },
    );
    return () => {
      live = false;
    };
  }, []);

  const markSeen = useCallback((id: number) => {
    setSeen((s) => {
      if (!(id > s)) return s;
      writeStored(SEEN_KEY, String(id));
      return id;
    });
  }, []);

  return { unseen: Math.max(fetched, logAlertId) > seen, markSeen };
}
