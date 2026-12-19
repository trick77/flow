import { useCallback, useEffect, useRef, useState } from "react";

import {
  routeFromLocation,
  type Route,
  type SettingsTab,
  type View,
} from "../shell/route";

// parseTarget reads a route from a same-origin URL: its path, or the query
// older links carry; anything else is null.
export function parseTarget(url: string): Route | null {
  let parsed: URL;
  try {
    parsed = new URL(url, "http://flow.invalid");
  } catch {
    return null;
  }
  if (parsed.host !== "flow.invalid") return null;
  return routeFromLocation(parsed.pathname, parsed.search);
}

// navigateMessage is the target of a service worker's flow:navigate
// message, null for any other message.
export function navigateMessage(data: unknown): Route | null {
  if (typeof data !== "object" || data === null) return null;
  const m = data as { type?: unknown; url?: unknown };
  if (m.type !== "flow:navigate" || typeof m.url !== "string") return null;
  if (!m.url.startsWith("/")) return null;
  return parseTarget(m.url);
}

// NAV_WAIT_MS: how long a worker's session target waits for its session to
// show up in the list.
export const NAV_WAIT_MS = 10_000;

interface Latest {
  loaded: boolean;
  sessionIds: readonly string[];
  // reads counts the list loads applied so far (useSessions).
  reads: number;
  onSession: (id: string) => void;
  // pageId: the one whose own page a view with an id shows (a schedule's,
  // a signal's); absent on a view that has none. settingsTab: the settings
  // tab a settings target names (General when it names none).
  onView: (
    view: Exclude<View, "session">,
    pageId?: string,
    settingsTab?: SettingsTab,
  ) => void;
  // onNone: Back or Forward led to an address that names nothing.
  onNone: () => void;
  reload: () => void | Promise<unknown>;
}

// Pending is a target not applied yet. source: Back and Forward (address)
// or the service worker. since is reads when it was taken; asked says the
// lists were read again for it; timer gives a worker's target up.
interface Pending {
  target: Route;
  source: "address" | "worker";
  since: number;
  asked: boolean;
  timer: ReturnType<typeof setTimeout> | null;
}
type Slot = { current: Pending | null };

function settle(slot: Slot) {
  if (slot.current?.timer) clearTimeout(slot.current.timer);
  slot.current = null;
}

// attempt applies the pending target if it can. A session the list does not
// hold (a tab that sat in the background has a stale one) asks for the
// lists once. A worker's target then waits for it, at most waitMs. An
// address's gives up once lists read after it was taken still lack it: a
// failed or dropped load says nothing, so no clock decides that.
function attempt(
  slot: Slot,
  now: Latest,
  waitMs: number,
  onExpire: () => void,
) {
  const p = slot.current;
  if (p === null || !now.loaded) return;
  const t = p.target;
  if (t.view !== "session") {
    settle(slot);
    if ((t.view === "schedules" || t.view === "signals") && t.id !== undefined)
      now.onView(t.view, t.id);
    else if (t.view === "settings")
      now.onView(t.view, undefined, t.tab ?? "general");
    else now.onView(t.view);
    return;
  }
  if (now.sessionIds.includes(t.id)) {
    settle(slot);
    now.onSession(t.id);
    return;
  }
  if (p.source === "address" && now.reads > p.since) {
    settle(slot);
    return;
  }
  if (!p.asked) {
    p.asked = true;
    void Promise.resolve(now.reload()).catch(() => {});
  }
  if (p.source === "worker" && p.timer === null) {
    p.timer = setTimeout(() => {
      if (slot.current === p) {
        slot.current = null;
        onExpire();
      }
    }, waitMs);
  }
}

// useNavigateTarget applies each target Back and Forward lead to and each
// one the service worker sends while it runs (the address the page opened
// with is the app's initial state). A session the list does not hold yet
// is waited for (see attempt); a newer target replaces one still waiting.
// pending says a target waits; cancel drops it (the owner went elsewhere).
export function useNavigateTarget({
  loaded,
  sessionIds,
  reads,
  onSession,
  onView,
  onNone,
  reload,
  waitMs = NAV_WAIT_MS,
}: Latest & { waitMs?: number }): { pending: boolean; cancel: () => void } {
  const slot = useRef<Pending | null>(null);
  const [pending, setPending] = useState(false);
  // expired counts worker targets given up by their clock: pending follows.
  const [expired, setExpired] = useState(0);
  const latest = useRef<Latest>({
    loaded,
    sessionIds,
    reads,
    onSession,
    onView,
    onNone,
    reload,
  });
  const wait = useRef(waitMs);
  useEffect(() => {
    latest.current = {
      loaded,
      sessionIds,
      reads,
      onSession,
      onView,
      onNone,
      reload,
    };
    wait.current = waitMs;
  });

  const run = useCallback(() => {
    attempt(slot, latest.current, wait.current, () => setExpired((n) => n + 1));
    setPending(slot.current !== null);
  }, []);

  const take = useCallback(
    (target: Route, source: Pending["source"]) => {
      settle(slot);
      slot.current = {
        target,
        source,
        since: latest.current.reads,
        asked: false,
        timer: null,
      };
      run();
    },
    [run],
  );

  const cancel = useCallback(() => {
    settle(slot);
    setPending(false);
  }, []);

  // Each list change or applied load may bring the session waited for, or
  // tell it is gone.
  useEffect(() => {
    run();
  }, [loaded, sessionIds, reads, expired, run]);

  useEffect(() => {
    const onPop = () => {
      const target = parseTarget(
        window.location.pathname + window.location.search,
      );
      if (target === null) {
        cancel();
        latest.current.onNone();
        return;
      }
      take(target, "address");
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, [cancel, take]);

  useEffect(() => {
    const worker = navigator.serviceWorker;
    if (!worker) return;
    const onMessage = (e: MessageEvent) => {
      const target = navigateMessage(e.data);
      if (target === null) return;
      take(target, "worker");
      // Taken (applied or waiting for its session): the worker opens no
      // window of its own.
      e.ports[0]?.postMessage({ type: "flow:navigated" });
    };
    worker.addEventListener("message", onMessage);
    return () => worker.removeEventListener("message", onMessage);
  }, [take]);

  // Unmounting stops the clock but keeps the target: Strict Mode unmounts
  // and mounts again, and the target must survive that.
  useEffect(
    () => () => {
      const p = slot.current;
      if (p?.timer) clearTimeout(p.timer);
      if (p) p.timer = null;
    },
    [],
  );

  return { pending, cancel };
}
