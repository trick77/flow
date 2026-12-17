import {
  createContext,
  useContext,
  type MouseEvent,
  type ReactNode,
} from "react";

import type { Provider, SessionStatus } from "../api/types.gen";
import { pathForRoute } from "../shell/route";

// ListedSession is what the session list says of a session: its title,
// status and model; undefined: not listed. null (no provider): nothing is
// known.
export const ListedSession = createContext<
  | ((id: string) =>
      | {
          title: string;
          status: SessionStatus;
          provider?: Provider;
          model?: string;
        }
      | undefined)
  | null
>(null);

// OpenSession is how a link inside the timeline opens another session in place; null (no provider): a plain link.
export const OpenSession = createContext<((id: string) => void) | null>(null);

// MainSession tells which session's address a listed session shows under: a
// child's main session, any other's own; undefined: the session is not
// listed. null (no provider): nothing is known of the list.
export const MainSession = createContext<
  ((id: string) => string | undefined) | null
>(null);

// SessionLink links to a session at its real address (a child's is its main
// session's): a plain left click opens it in place, every other click (new
// tab, window) is the browser's. listedOnly: a session no longer listed is
// plain text.
export function SessionLink({
  id,
  children,
  className,
  listedOnly = false,
}: {
  id: string;
  children: ReactNode;
  className?: string;
  listedOnly?: boolean;
}) {
  const open = useContext(OpenSession);
  const mainOf = useContext(MainSession);
  const main = mainOf?.(id);
  if (listedOnly && mainOf !== null && main === undefined) {
    return <span className={className}>{children}</span>;
  }
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (
      open === null ||
      e.button !== 0 ||
      e.metaKey ||
      e.ctrlKey ||
      e.shiftKey ||
      e.altKey
    ) {
      return;
    }
    e.preventDefault();
    open(id);
  };
  return (
    <a
      href={pathForRoute({ view: "session", id: main ?? id })}
      className={className}
      onClick={onClick}
    >
      {children}
    </a>
  );
}
