import {
  createContext,
  useContext,
  useMemo,
  useState,
  type ReactNode,
} from "react";

import { shortId } from "./previewLink";
import { usePreviews, type PreviewsState } from "./usePreviews";

// PreviewList is the header's preview list: open or not, and whether it
// says why it opened by itself (note).
export interface PreviewList {
  open: boolean;
  note: boolean;
}

// PreviewSession is what the session's preview parts share: one poll of its
// ports and the header list's state.
export interface PreviewSession {
  sessionId: string;
  short: string;
  enabled: boolean;
  state: PreviewsState;
  refresh: () => void;
  list: PreviewList;
  setList: (list: PreviewList) => void;
}

const Ctx = createContext<PreviewSession | null>(null);

// usePreviewSession is the session's shared preview state; null outside a
// PreviewProvider (a card outside a session, tests).
export function usePreviewSession(): PreviewSession | null {
  return useContext(Ctx);
}

const CLOSED: PreviewList = { open: false, note: false };

// PreviewProvider polls the session's ports once (while enabled) for every
// preview part under it. initialList: the header list as it starts.
export function PreviewProvider({
  sessionId,
  enabled,
  ask,
  children,
}: {
  sessionId: string;
  enabled: boolean;
  // ask: each new value opens the header list with its note (a signed-out
  // preview page sent the owner here).
  ask?: number;
  children: ReactNode;
}) {
  const { state, refresh } = usePreviews(sessionId, enabled);
  const [list, setList] = useState(
    ask === undefined ? CLOSED : { open: true, note: true },
  );
  // Set during render, not in an effect: the list opens in this very frame.
  const [seenAsk, setSeenAsk] = useState(ask);
  if (ask !== seenAsk) {
    setSeenAsk(ask);
    if (ask !== undefined) setList({ open: true, note: true });
  }
  const value = useMemo(
    () => ({
      sessionId,
      short: shortId(sessionId),
      enabled,
      state,
      refresh,
      list,
      setList,
    }),
    [sessionId, enabled, state, refresh, list],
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
