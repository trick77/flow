import { useEffect, useMemo, useState } from "react";

import { readSessionLogBefore } from "../api";
import { readEvent } from "../contract/events";
import type { TypedEvent } from "../contract/events.gen";
import { foldEvents, type Folded } from "./fold";
import { emptyStream } from "./state";

// A log at least this long opens with a preview of its end: below it, the
// whole read-back takes no longer than the page would.
export const previewMinSeq = 2000;
// The preview's page: the log's last events. Not cut to a turn's start: a
// long turn (thousands of events) would leave nothing; the fold passes over a
// finished call whose start is before the page.
export const previewLimit = 500;

// useLogPreview: the end of a long session's log, folded on its own, while
// the stream reads the whole log back. Asked once, when the view opens with
// no read-back done (wanted) for a log of at least previewMinSeq events. Gone
// once the stream's fold holds all of it: the read-back ended, or reached the
// page's last seq (readSeq). Not on the timeline's reveal: its timers may show
// the read-back while it still stands at the log's start. A failed read
// leaves no preview: the view waits as without one. Read once: it never
// hears a request settle, so its waiting cards answer only while the
// session's live status waits (SessionView). The rest the view derives from
// the whole log (the queue, tasks, context) comes with the read-back.
export function useLogPreview(
  sessionId: string,
  lastSeq: number | undefined,
  wanted: boolean,
  ended: boolean,
  readSeq: number,
): Folded | undefined {
  // Decided at mount: a view whose read-back is done shows that.
  const [ask] = useState(
    () => wanted && lastSeq !== undefined && lastSeq >= previewMinSeq,
  );
  const [events, setEvents] = useState<TypedEvent[]>();
  const pageEnd = events?.[events.length - 1]?.seq;
  const done = ended || (pageEnd !== undefined && readSeq >= pageEnd);
  // Done: the page goes with its fold (set during render, no extra frame).
  if (done && events !== undefined) setEvents(undefined);
  useEffect(() => {
    if (!ask || ended || lastSeq === undefined) return;
    const abort = new AbortController();
    readSessionLogBefore(sessionId, lastSeq + 1, previewLimit, abort.signal)
      .then((page) => {
        if (abort.signal.aborted) return;
        const read = page.events
          .map(readEvent)
          .filter((e): e is TypedEvent => e !== null);
        setEvents(read);
      })
      .catch(() => {});
    return () => abort.abort();
    // Once per view, the page's end the summary's seq at mount; a read-back
    // ended first drops the read.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ask, sessionId, ended]);
  return useMemo(() => {
    if (done || events === undefined || events.length === 0) return undefined;
    return foldEvents({ ...emptyStream, events, lastSeq: pageEnd ?? 0 });
  }, [done, events, pageEnd]);
}
