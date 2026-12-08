import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useState,
  type ReactNode,
} from "react";

import { shortId } from "./previewLink";
import { usePreviews, type PreviewsState } from "./usePreviews";

// PreviewAsk is the target a signed-out preview page asked for: its port
// (0: files) and the path it was on.
export interface PreviewAsk {
  port: number;
  to?: string;
}

// PreviewNotice says the list was asked for while it cannot show (the
// sandbox does not run): ask, the target asked for, if a preview page did.
export interface PreviewNotice {
  ask: PreviewAsk | null;
}

// PreviewSession is what the session's preview parts share: one poll of its
// ports and the header list's state.
export interface PreviewSession {
  sessionId: string;
  short: string;
  // enabled: the ports are read (the sandbox runs, the session is shown).
  enabled: boolean;
  state: PreviewsState;
  refresh: () => void;
  // The header's list: open, and the asked target it shows first while open.
  listOpen: boolean;
  ask: PreviewAsk | null;
  // openList opens the list, or while it cannot show puts up the notice.
  openList: () => void;
  // closeList closes the list; the ask goes with it, shown once.
  closeList: () => void;
  // notice: the list waits for the sandbox; dismissNotice takes it down.
  notice: PreviewNotice | null;
  dismissNotice: () => void;
  // watchPorts: a card with a port is on screen, the ports are read often
  // until the returned function is called.
  watchPorts: () => () => void;
  // The Requests dialog: held here, not by the list or its button, so it
  // stays open whatever they do (the sandbox stops, the button goes).
  requestsOpen: boolean;
  openRequests: () => void;
  closeRequests: () => void;
}

const Ctx = createContext<PreviewSession | null>(null);

// usePreviewSession is the session's shared preview state; null outside a
// PreviewProvider (a card outside a session, tests).
export function usePreviewSession(): PreviewSession | null {
  return useContext(Ctx);
}

// SessionByShort finds the listed session with a short id, for the preview
// links of sessions other than the one shown; null (no provider): none is
// known.
export const SessionByShort = createContext<
  ((short: string) => string | undefined) | null
>(null);

// typing: the focus is in a field; a list opening by itself would take it.
function typing(): boolean {
  const el = document.activeElement;
  return (
    el instanceof HTMLElement &&
    (el.isContentEditable || el.closest("input, textarea, select") !== null)
  );
}

// Waiting is a list asked for that has not shown yet: noticed once the
// notice stood on screen (the sandbox did not run), dismissed once the
// owner took it down.
interface Waiting {
  ask: PreviewAsk | null;
  noticed: boolean;
  dismissed: boolean;
}

// PreviewProvider polls the session's ports once (while enabled) for every
// preview part under it: often while the list is open or a card with a port
// is on screen, seldom otherwise. A list asked for while it cannot show
// waits: a notice says why while the ports are not read; once they are, the
// list opens if the notice was still up and the owner is not typing (else
// the asked row waits in the list for the button).
export function PreviewProvider({
  sessionId,
  enabled,
  ask,
  onAskDone,
  children,
}: {
  sessionId: string;
  enabled: boolean;
  // ask: a new one opens the header list with it as its first row (a
  // signed-out preview page sent the owner here); onAskDone is told once
  // the list closed with it, so it is not asked again.
  ask?: PreviewAsk;
  onAskDone?: () => void;
  children: ReactNode;
}) {
  const [listOpen, setListOpen] = useState(false);
  const [shownAsk, setShownAsk] = useState<PreviewAsk | null>(null);
  const [waiting, setWaiting] = useState<Waiting | null>(null);
  const [watchers, setWatchers] = useState(0);
  // The session the Requests dialog was opened for: another session's view
  // does not show it.
  const [requestsFor, setRequestsFor] = useState<string | null>(null);
  const requestsOpen = requestsFor === sessionId;
  const openRequests = useCallback(
    () => setRequestsFor(sessionId),
    [sessionId],
  );
  const closeRequests = useCallback(() => setRequestsFor(null), []);
  const { state, refresh } = usePreviews(
    sessionId,
    enabled,
    listOpen || watchers > 0,
  );
  const readable = state.kind === "ready" || state.kind === "error";
  const canShow = enabled && readable;

  // Set during render, not in an effect: the list opens in this very frame.
  const [seenAsk, setSeenAsk] = useState<PreviewAsk | undefined>(undefined);
  if (ask !== seenAsk) {
    setSeenAsk(ask);
    if (ask !== undefined) {
      setShownAsk(ask);
      setWaiting({ ask, noticed: false, dismissed: false });
    }
  }
  if (waiting !== null) {
    if (state.kind === "off") {
      // No previews here: nothing to wait for, nothing left open for later.
      setWaiting(null);
      setShownAsk(null);
    } else if (canShow) {
      setWaiting(null);
      if (!waiting.noticed || (!waiting.dismissed && !typing())) {
        setListOpen(true);
      }
    } else if (!enabled && !waiting.noticed) {
      setWaiting({ ...waiting, noticed: true });
    }
  }
  // The sandbox stopped under an open list: it closes, a reopen waits.
  if (listOpen && !canShow && state.kind !== "loading") setListOpen(false);

  const closeList = useCallback(() => {
    setListOpen(false);
    setShownAsk(null);
    if (shownAsk !== null) onAskDone?.();
  }, [shownAsk, onAskDone]);
  const openList = useCallback(() => {
    if (canShow) setListOpen(true);
    else setWaiting({ ask: null, noticed: false, dismissed: false });
  }, [canShow]);
  const dismissNotice = useCallback(
    () => setWaiting((w) => (w ? { ...w, dismissed: true } : w)),
    [],
  );
  const watchPorts = useCallback(() => {
    setWatchers((n) => n + 1);
    let on = true;
    return () => {
      if (!on) return;
      on = false;
      setWatchers((n) => n - 1);
    };
  }, []);
  const value = useMemo(
    () => ({
      sessionId,
      short: shortId(sessionId),
      enabled,
      state,
      refresh,
      listOpen,
      ask: listOpen ? shownAsk : null,
      openList,
      closeList,
      notice:
        waiting !== null && waiting.noticed && !waiting.dismissed
          ? { ask: waiting.ask }
          : null,
      dismissNotice,
      watchPorts,
      requestsOpen,
      openRequests,
      closeRequests,
    }),
    [
      requestsOpen,
      openRequests,
      closeRequests,
      sessionId,
      enabled,
      state,
      refresh,
      listOpen,
      shownAsk,
      openList,
      closeList,
      waiting,
      dismissNotice,
      watchPorts,
    ],
  );
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

// PortStatus is what a card knows of a port: listening, stopped (a read
// taken after since says so), unknown (no such read yet, no provider), or
// down: the sandbox does not run.
export type PortStatus = "listening" | "stopped" | "unknown" | "down";

// readsOf is the shared poll's count of successful reads so far.
export function readsOf(session: PreviewSession | null): number {
  return session?.state.kind === "ready" ? session.state.reads : 0;
}

// portStatus is port's status as of the reads after since (readsOf). A stray
// listens like any other: opening its address is how it becomes a target.
export function portStatus(
  session: PreviewSession | null,
  port: number,
  since = 0,
): PortStatus {
  if (!session) return "unknown";
  if (!session.enabled) return "down";
  const s = session.state;
  if (s.kind !== "ready" || s.reads <= since) return "unknown";
  return s.items.some((p) => p.port === port && p.listening)
    ? "listening"
    : "stopped";
}

// portListening: whether port listens; false while the sandbox does not run,
// undefined while no read says (no provider, not read yet, an error).
export function portListening(
  session: PreviewSession | null,
  port: number,
): boolean | undefined {
  const s = portStatus(session, port);
  return s === "unknown" ? undefined : s === "listening";
}

// previewsOn: previews are set up and read now (the sandbox runs).
export function previewsOn(session: PreviewSession | null): boolean {
  return session !== null && session.enabled && session.state.kind === "ready";
}
