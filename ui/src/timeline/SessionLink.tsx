import {
  createContext,
  useContext,
  type MouseEvent,
  type ReactNode,
} from "react";

import { pathForRoute } from "../shell/route";

// OpenSession is how a link inside the timeline opens another session in place; null (no provider): a plain link.
export const OpenSession = createContext<((id: string) => void) | null>(null);

// SessionLink links to a session at its real address: a plain left click
// opens it in place, every other click (new tab, window) is the browser's.
export function SessionLink({
  id,
  children,
  className,
}: {
  id: string;
  children: ReactNode;
  className?: string;
}) {
  const open = useContext(OpenSession);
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
      href={pathForRoute({ view: "session", id })}
      className={className}
      onClick={onClick}
    >
      {children}
    </a>
  );
}
