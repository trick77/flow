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

// PreviewSession is what the session's preview parts share: one poll of its
// ports and the header list's state.
export interface PreviewSession {
  sessionId: string;
  short: string;
  enabled: boolean;
  state: PreviewsState;
  refresh: () => void;
  // The header's list: open, and the asked target it shows first while open.
  listOpen: boolean;
  ask: PreviewAsk | null;
  openList: () => void;
  // closeList closes the list; the ask goes with it, shown once.
  closeList: () => void;
  // watchPorts: a card with a port is on screen, the ports are read often
  // until the returned function is called.
  watchPorts: () => () => void;
}

const Ctx = createContext<PreviewSession | null>(null);

// usePreviewSession is the session's shared preview state; null outside a
// PreviewProvider (a card outside a session, tests).
export function usePreviewSession(): PreviewSession | null {
  return useContext(Ctx);
}

// PreviewProvider polls the session's ports once (while enabled) for every
// preview part under it: often while the list is open or a card with a port
// is on screen, seldom otherwise.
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
  const [wantOpen, setWantOpen] = useState(ask !== undefined);
  const [shownAsk, setShownAsk] = useState<PreviewAsk | null>(ask ?? null);
  const [watchers, setWatchers] = useState(0);
  // Set during render, not in an effect: the list opens in this very frame.
  const [seenAsk, setSeenAsk] = useState(ask);
  if (ask !== seenAsk) {
    setSeenAsk(ask);
    if (ask !== undefined) {
      setShownAsk(ask);
      setWantOpen(true);
    }
  }
  // The poll's last state decides whether the list can show; the list's
  // wish decides how often it reads.
  const { state, refresh } = usePreviews(
    sessionId,
    enabled,
    wantOpen || watchers > 0,
  );
  // Previews off: no list, nothing left open for later.
  const listOpen = wantOpen && state.kind !== "off";
  const closeList = useCallback(() => {
    setWantOpen(false);
    setShownAsk(null);
    if (shownAsk !== null) onAskDone?.();
  }, [shownAsk, onAskDone]);
  const openList = useCallback(() => setWantOpen(true), []);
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
      watchPorts,
    }),
    [
      sessionId,
      enabled,
      state,
      refresh,
      listOpen,
      shownAsk,
      openList,
      closeList,
      watchPorts,
    ],
  );
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

// portListening: whether the shared poll knows port to listen; undefined
// while it does not know (no provider, not read yet, an error).
export function portListening(
  session: PreviewSession | null,
  port: number,
): boolean | undefined {
  if (!session || session.state.kind !== "ready") return undefined;
  return session.state.items.some((p) => p.port === port && p.listening);
}
