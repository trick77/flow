import {
  useCallback,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import type { EventSourceCtor } from "../api";
import type { SessionStatus } from "../contract/events.gen";
import { forgetAllSessions, viewSession } from "./sessionStreams";
import type { StreamState } from "./state";

// clearSessionStreamCache forgets every remembered stream (tests).
export function clearSessionStreamCache(): void {
  forgetAllSessions();
}

// useSessionStream follows one session's event stream for as long as the
// component lives; mount it with key={sessionId} so a switch starts afresh,
// from the remembered state of that session if there is one.
// onStatus hears each session.status past sinceSeq (the summary's lastSeq):
// the stream replays the log from its start, and a status the row has
// mirrored already, or overruled (a turn cut off by a sandbox stop), must not
// overwrite the row's.
export function useSessionStream(
  sessionId: string,
  opts: {
    EventSource?: EventSourceCtor;
    onStatus?: (status: SessionStatus) => void;
    sinceSeq?: number;
  } = {},
): StreamState {
  // sinceSeq as it was at mount: what the log holds past it is news.
  const [view] = useState(() => viewSession(sessionId, opts.sinceSeq));
  const onStatus = useRef(opts.onStatus);
  const sinceSeq = useRef(opts.sinceSeq ?? 0);
  useEffect(() => {
    onStatus.current = opts.onStatus;
    sinceSeq.current = opts.sinceSeq ?? 0;
  });
  const { EventSource } = opts;
  const subscribe = useCallback(
    (notify: () => void) =>
      view.attach({
        EventSource,
        notify,
        onEvents: (events) => {
          for (const event of events) {
            if (
              event.kind === "session.status" &&
              (event.seq ?? Infinity) > sinceSeq.current
            ) {
              onStatus.current?.(event.data.status);
            }
          }
        },
      }),
    [view, EventSource],
  );
  return useSyncExternalStore(subscribe, view.snapshot);
}
