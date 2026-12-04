import { useEffect, useRef, useState } from "react";

// Target is where a push notification's URL leads: a session, or a page.
export type Target = { session: string } | { view: "settings" | "projects" };

// parseTarget reads a target from a URL's query ("/?session=<id>",
// "/?view=settings", "?view=projects"); anything else is null.
export function parseTarget(url: string): Target | null {
  let parsed: URL;
  try {
    parsed = new URL(url, "http://flow.invalid");
  } catch {
    return null;
  }
  if (parsed.host !== "flow.invalid") return null;
  const q = parsed.searchParams;
  const session = q.get("session");
  if (session !== null) return session === "" ? null : { session };
  const view = q.get("view");
  if (view === "settings" || view === "projects") return { view };
  return null;
}

// navigateMessage is the target of a service worker's flow:navigate
// message, null for any other message.
export function navigateMessage(data: unknown): Target | null {
  if (typeof data !== "object" || data === null) return null;
  const m = data as { type?: unknown; url?: unknown };
  if (m.type !== "flow:navigate" || typeof m.url !== "string") return null;
  if (!m.url.startsWith("/")) return null;
  return parseTarget(m.url);
}

// stripQuery takes the target's parameters off the address, so a reload
// does not jump again.
function stripQuery() {
  const params = new URLSearchParams(window.location.search);
  params.delete("session");
  params.delete("view");
  const rest = params.toString();
  window.history.replaceState(
    window.history.state,
    "",
    window.location.pathname + (rest ? `?${rest}` : "") + window.location.hash,
  );
}

// NAV_WAIT_MS: how long a session target waits for its session to show up
// in the list.
export const NAV_WAIT_MS = 10_000;

interface Latest {
  loaded: boolean;
  sessionIds: readonly string[];
  onSession: (id: string) => void;
  onView: (view: "settings" | "projects") => void;
  reload: () => void;
}

// Pending is a target not applied yet: asked says the lists were read again
// for it; timer gives it up.
interface Pending {
  target: Target;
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
// lists once and waits for it, at most waitMs.
function attempt(slot: Slot, now: Latest, waitMs: number) {
  const p = slot.current;
  if (p === null || !now.loaded) return;
  const t = p.target;
  if ("view" in t) {
    settle(slot);
    now.onView(t.view);
    return;
  }
  if (now.sessionIds.includes(t.session)) {
    settle(slot);
    now.onSession(t.session);
    return;
  }
  if (!p.asked) {
    p.asked = true;
    now.reload();
  }
  if (p.timer === null) {
    p.timer = setTimeout(() => {
      if (slot.current === p) slot.current = null;
    }, waitMs);
  }
}

// useNavigateTarget applies the target the page was opened with (once the
// sessions are loaded) and each one the service worker sends while it runs.
// A session the list does not hold yet is waited for (see attempt); a newer
// target replaces one still waiting.
export function useNavigateTarget({
  loaded,
  sessionIds,
  onSession,
  onView,
  reload,
  waitMs = NAV_WAIT_MS,
}: Latest & { waitMs?: number }): void {
  // Read once, at mount; the address loses it right away.
  const [initial] = useState(() => parseTarget(window.location.search));
  const pending = useRef<Pending | null>(
    initial === null ? null : { target: initial, asked: false, timer: null },
  );
  const latest = useRef<Latest>({
    loaded,
    sessionIds,
    onSession,
    onView,
    reload,
  });
  const wait = useRef(waitMs);
  useEffect(() => {
    latest.current = { loaded, sessionIds, onSession, onView, reload };
    wait.current = waitMs;
  });

  useEffect(() => {
    if (initial !== null) stripQuery();
  }, [initial]);

  // Each change of the list may bring the session waited for.
  useEffect(() => {
    attempt(pending, latest.current, wait.current);
  }, [loaded, sessionIds]);

  useEffect(() => {
    const worker = navigator.serviceWorker;
    if (!worker) return;
    const onMessage = (e: MessageEvent) => {
      const target = navigateMessage(e.data);
      if (target === null) return;
      settle(pending);
      pending.current = { target, asked: false, timer: null };
      attempt(pending, latest.current, wait.current);
      // Taken (applied or waiting for its session): the worker opens no
      // window of its own.
      e.ports[0]?.postMessage({ type: "flow:navigated" });
    };
    worker.addEventListener("message", onMessage);
    return () => worker.removeEventListener("message", onMessage);
  }, []);

  // Unmounting stops the clock but keeps the target: Strict Mode unmounts
  // and mounts again, and the target must survive that.
  useEffect(
    () => () => {
      const p = pending.current;
      if (p?.timer) clearTimeout(p.timer);
      if (p) p.timer = null;
    },
    [],
  );
}
