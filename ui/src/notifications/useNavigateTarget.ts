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

// useNavigateTarget applies the target the page was opened with (once the
// sessions are loaded) and each one the service worker sends while it runs:
// a session the list does not hold is ignored.
export function useNavigateTarget({
  loaded,
  sessionIds,
  onSession,
  onView,
}: {
  loaded: boolean;
  sessionIds: readonly string[];
  onSession: (id: string) => void;
  onView: (view: "settings" | "projects") => void;
}): void {
  // Read once, at mount; the address loses it right away.
  const [initial] = useState(() => parseTarget(window.location.search));
  const pending = useRef<Target | null>(initial);
  const latest = useRef({ loaded, sessionIds, onSession, onView });
  useEffect(() => {
    latest.current = { loaded, sessionIds, onSession, onView };
  });

  useEffect(() => {
    if (initial !== null) stripQuery();
  }, [initial]);

  useEffect(() => {
    const target = pending.current;
    if (!loaded || target === null) return;
    pending.current = null;
    apply(target, latest.current);
  }, [loaded]);

  useEffect(() => {
    const worker = navigator.serviceWorker;
    if (!worker) return;
    const onMessage = (e: MessageEvent) => {
      const target = navigateMessage(e.data);
      if (target === null) return;
      if (!latest.current.loaded) {
        pending.current = target;
        return;
      }
      apply(target, latest.current);
    };
    worker.addEventListener("message", onMessage);
    return () => worker.removeEventListener("message", onMessage);
  }, []);
}

function apply(
  target: Target,
  {
    sessionIds,
    onSession,
    onView,
  }: {
    sessionIds: readonly string[];
    onSession: (id: string) => void;
    onView: (view: "settings" | "projects") => void;
  },
) {
  if ("view" in target) {
    onView(target.view);
    return;
  }
  if (sessionIds.includes(target.session)) onSession(target.session);
}
