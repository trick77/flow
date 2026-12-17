import { useEffect, useState, type MouseEvent, type ReactNode } from "react";

import { listArchivedSessions } from "../api";
import type { SessionSummary } from "../api/types.gen";
import { pathForRoute } from "../shell/route";
import { useChatState } from "./ChatProvider";

// A session the agent names in backticks is its full id (the Flow session id,
// a UUID). In a chat such a code span is a link: a listed session opens like
// the timeline's SessionLink, an archived one opens the archived page on its
// row. An id neither list holds stays plain inline code.
export const SESSION_ID =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// The titles of the archived sessions asked about, per id (null: not
// archived). Capped: a chat that names many sessions must not grow it without
// end. The list behind the lookups is held only while one is in flight.
const titles = new Map<string, string | null>();
const CAP = 128;

let inFlight: Promise<readonly SessionSummary[]> | null = null;

function archivedList(): Promise<readonly SessionSummary[]> {
  inFlight ??= listArchivedSessions()
    .then((list) => list.items)
    .finally(() => {
      inFlight = null;
    });
  return inFlight;
}

function remember(id: string, title: string | null): void {
  if (titles.size >= CAP && !titles.has(id)) {
    const oldest = titles.keys().next().value;
    if (oldest !== undefined) titles.delete(oldest);
  }
  titles.set(id, title);
}

// archivedTitleNow is what the cache holds of an id: its archived title,
// null (not archived) or undefined (not asked yet).
export function archivedTitleNow(id: string): string | null | undefined {
  return titles.get(id);
}

// archivedTitle resolves an id against the archived sessions, lazily: only
// ids the chat names are looked up, one list read for whichever arrive
// together. A failed read answers as unknown and is not cached (a later render
// may ask again).
export async function archivedTitle(id: string): Promise<string | null> {
  const hit = titles.get(id);
  if (hit !== undefined) return hit;
  try {
    const s = (await archivedList()).find((x) => x.id === id);
    remember(id, s?.title ?? null);
    return s?.title ?? null;
  } catch {
    return null;
  }
}

// forgetArchived forgets the lookups (tests).
export function forgetArchived(): void {
  titles.clear();
  inFlight = null;
}

// SessionCodeLink is a session id as a link, or plain code while it is not
// known to be one. Both links close the chat panel on activation.
export function SessionCodeLink({ id }: { id: string }): ReactNode {
  const chat = useChatState();
  const listed = chat.links.listed.get(id);
  const [title, setTitle] = useState<string | null | undefined>(() =>
    archivedTitleNow(id),
  );
  useEffect(() => {
    if (listed !== undefined) return;
    let live = true;
    void archivedTitle(id).then((t) => {
      if (live) setTitle(t);
    });
    return () => {
      live = false;
    };
  }, [id, listed]);
  const go = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
      return;
    }
    e.preventDefault();
    chat.setOpen(false);
    if (listed !== undefined) chat.links.onSelect(id);
    else if (title != null) chat.links.openArchived({ id });
  };
  if (listed !== undefined) {
    return (
      <a
        className="fc-sess"
        href={pathForRoute({ view: "session", id })}
        onClick={go}
      >
        {listed.title || id}
      </a>
    );
  }
  if (title != null) {
    return (
      <a
        className="fc-sess"
        href={pathForRoute({ view: "archived" })}
        onClick={go}
      >
        {title || id}
      </a>
    );
  }
  return <code>{id}</code>;
}
